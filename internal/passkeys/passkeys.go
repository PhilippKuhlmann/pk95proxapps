// Package passkeys signs users in with the fingerprint, face or PIN of their device. It keeps the table and
// the format of 1.x (laravel/passkeys), so existing passkeys work, also after going back.
package passkeys

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"

	"pk95proxapps/internal/store"
)

// ErrRefused means that the answer of the browser does not fit: other address, old question, unknown key.
// The reason stays out of the log and out of the answer.
var ErrRefused = errors.New("der Passkey wurde nicht angenommen")

// Two minutes: signing in with a phone (QR code) takes a moment.
const timeout = 2 * time.Minute

// Question is what the browser gets (Options) and what Core remembers until the answer (Session).
type Question struct {
	Options any
	Session Session
}

type Session = webauthn.SessionData

type Service struct {
	Origin string // the only address on which passkeys work
	store  *store.Store
	secret string
	web    *webauthn.WebAuthn // nil when the address allows none: an IP address
	now    func() time.Time
}

// New prepares passkeys for one address (APP_URL). It never comes from a request, so a forged Host header
// changes nothing. secret is APP_KEY as 1.x knows it.
func New(st *store.Store, address *url.URL, secret string, now func() time.Time) *Service {
	scheme, host, port := strings.ToLower(address.Scheme), strings.ToLower(address.Hostname()), address.Port()
	origin := scheme + "://" + host
	if strings.Contains(host, ":") {
		origin = scheme + "://[" + host + "]"
	}
	if port != "" && !(scheme == "https" && port == "443") && !(scheme == "http" && port == "80") {
		origin += ":" + port
	}
	limit := webauthn.TimeoutConfig{Enforce: true, Timeout: timeout, TimeoutUVD: timeout}
	web, err := webauthn.New(&webauthn.Config{
		RPID: host, RPDisplayName: host, RPOrigins: []string{origin},
		AttestationPreference: protocol.PreferNoAttestation,
		Timeouts:              webauthn.TimeoutsConfig{Login: limit, Registration: limit},
	})
	if err != nil { // the account page explains it (resources/js/passkeys.js), everything else works
		web = nil
	}
	return &Service{Origin: origin, store: st, secret: secret, web: web, now: now}
}

// Passkey is an entry of the list on the account page.
type Passkey struct {
	ID               int64
	Name             string
	Authenticator    string // "iCloud Keychain", empty when unknown
	Created, LastUse time.Time
	record           record
}

// record is what PHP stores as JSON in the column "credential"; binary values are base64url without padding.
type record struct {
	ID             string   `json:"publicKeyCredentialId"`
	Type           string   `json:"type"`
	Transports     []string `json:"transports"`
	Attestation    string   `json:"attestationType"`
	TrustPath      any      `json:"trustPath"`
	AAGUID         string   `json:"aaguid"`
	PublicKey      string   `json:"credentialPublicKey"`
	UserHandle     string   `json:"userHandle"`
	Counter        uint32   `json:"counter"`
	BackupEligible *bool    `json:"backupEligible,omitempty"`
	BackupStatus   *bool    `json:"backupStatus,omitempty"`
	UVInitialized  *bool    `json:"uvInitialized,omitempty"`
}

var b64 = base64.RawURLEncoding

func (r *record) credential() (webauthn.Credential, error) {
	id, err := b64.DecodeString(r.ID)
	if err != nil {
		return webauthn.Credential{}, err
	}
	key, err := b64.DecodeString(r.PublicKey)
	if err != nil {
		return webauthn.Credential{}, err
	}
	c := webauthn.Credential{ID: id, PublicKey: key, AttestationType: r.Attestation, AttestationFormat: "none"}
	for _, t := range r.Transports {
		c.Transport = append(c.Transport, protocol.AuthenticatorTransport(t))
	}
	if aaguid, err := uuid.Parse(r.AAGUID); err == nil {
		c.Authenticator.AAGUID = aaguid[:]
	}
	c.Authenticator.SignCount = r.Counter
	return c, nil
}

// update takes over what changes with every use.
func (r *record) update(c *webauthn.Credential) {
	eligible, backedUp, verified := c.Flags.BackupEligible, c.Flags.BackupState, true // without verification nothing gets here
	r.Counter, r.BackupEligible, r.BackupStatus, r.UVInitialized = c.Authenticator.SignCount, &eligible, &backedUp, &verified
}

func (s *Service) query(ctx context.Context, where string, args ...any) ([]Passkey, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id, name, credential, last_used_at, created_at FROM passkeys `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Passkey
	for rows.Next() {
		var p Passkey
		var raw string
		var used, created store.Time
		if err := rows.Scan(&p.ID, &p.Name, &raw, &used, &created); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &p.record); err != nil {
			return nil, fmt.Errorf("Passkey %d: %w", p.ID, err)
		}
		p.LastUse, p.Created, p.Authenticator = used.Time, created.Time, authenticators[p.record.AAGUID]
		out = append(out, p)
	}
	return out, rows.Err()
}

// List returns the passkeys of a user, the newest first.
func (s *Service) List(ctx context.Context, userID int64) ([]Passkey, error) {
	return s.query(ctx, `WHERE user_id = ? ORDER BY id DESC`, userID)
}

// Any says whether somebody has a passkey; without one the sign-in page does not offer it.
func (s *Service) Any(ctx context.Context) (bool, error) {
	var found bool
	err := s.store.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM passkeys)`).Scan(&found)
	return found, err
}

// Remove deletes a passkey of the user; owned is false when it belongs to somebody else.
func (s *Service) Remove(ctx context.Context, userID, id int64) (owned bool, err error) {
	var owner int64
	err = s.store.DB.QueryRowContext(ctx, `SELECT user_id FROM passkeys WHERE id = ?`, id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return false, store.ErrNotFound
	}
	if err != nil || owner != userID {
		return false, err
	}
	_, err = s.store.DB.ExecContext(ctx, `DELETE FROM passkeys WHERE id = ? AND user_id = ?`, id, userID)
	return true, err
}

// account is a user as the WebAuthn library sees it.
type account struct {
	handle      []byte
	name        string
	credentials []webauthn.Credential
}

func (a *account) WebAuthnID() []byte                         { return a.handle }
func (a *account) WebAuthnName() string                       { return a.name }
func (a *account) WebAuthnDisplayName() string                { return a.name }
func (a *account) WebAuthnCredentials() []webauthn.Credential { return a.credentials }

// handle names the user on the device without telling who it is. The same as in 1.x: hexadecimal, because
// some devices damage other bytes.
func (s *Service) handle(userID int64) []byte {
	mac := hmac.New(sha256.New, []byte(s.secret))
	fmt.Fprintf(mac, "users|%d", userID)
	return []byte(hex.EncodeToString(mac.Sum(nil)))
}

// Register asks the browser to create a passkey: one that signs in without a user name and checks finger,
// face or PIN. Devices that have one already are excluded.
func (s *Service) Register(ctx context.Context, u *store.User) (*Question, error) {
	if s.web == nil {
		return nil, ErrRefused
	}
	list, err := s.List(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	exclude := []protocol.CredentialDescriptor{}
	for _, p := range list {
		c, err := p.record.credential()
		if err != nil {
			return nil, fmt.Errorf("Passkey %d: %w", p.ID, err)
		}
		exclude = append(exclude, c.Descriptor())
	}
	options, session, err := s.web.BeginRegistration(&account{handle: s.handle(u.ID), name: u.Username},
		webauthn.WithExclusions(exclude),
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey: protocol.ResidentKeyRequirementRequired, RequireResidentKey: protocol.ResidentKeyRequired(), UserVerification: protocol.VerificationRequired,
		}),
		webauthn.WithCredentialParameters([]protocol.CredentialParameter{
			{Type: protocol.PublicKeyCredentialType, Algorithm: webauthncose.AlgES256},
			{Type: protocol.PublicKeyCredentialType, Algorithm: webauthncose.AlgRS256}, // older Windows Hello
		}))
	if err != nil {
		return nil, err
	}
	return &Question{Options: options.Response, Session: *session}, nil
}

// Add checks the answer to Register and stores the new passkey.
func (s *Service) Add(ctx context.Context, u *store.User, name string, session Session, answer []byte) (int64, error) {
	parsed, err := protocol.ParseCredentialCreationResponseBytes(answer)
	if err != nil || s.web == nil {
		return 0, ErrRefused
	}
	handle := s.handle(u.ID)
	c, err := s.web.CreateCredential(&account{handle: handle, name: u.Username}, session, parsed)
	if err != nil {
		return 0, ErrRefused
	}
	aaguid, err := uuid.FromBytes(c.Authenticator.AAGUID)
	if err != nil {
		return 0, ErrRefused
	}
	// Core asks for no statement about the maker of the device, so it claims none
	r := record{ID: b64.EncodeToString(c.ID), Type: "public-key", Transports: []string{}, Attestation: "none", TrustPath: []string{},
		AAGUID: aaguid.String(), PublicKey: b64.EncodeToString(c.PublicKey), UserHandle: b64.EncodeToString(handle)}
	for _, t := range c.Transport {
		r.Transports = append(r.Transports, string(t))
	}
	r.update(c)
	raw, err := json.Marshal(r)
	if err != nil {
		return 0, err
	}
	now := store.DBTime(s.now())
	res, err := s.store.DB.ExecContext(ctx, `INSERT INTO passkeys (user_id, name, credential_id, credential, created_at, updated_at)
		SELECT ?, ?, ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM passkeys WHERE credential_id = ?)`, u.ID, name, r.ID, string(raw), now, now, r.ID)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 { // known already
		return 0, errors.Join(ErrRefused, err)
	}
	return res.LastInsertId()
}

// SignIn asks the browser for any passkey of this address.
func (s *Service) SignIn() (*Question, error) {
	if s.web == nil {
		return nil, ErrRefused
	}
	options, session, err := s.web.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, err
	}
	return &Question{Options: options.Response, Session: *session}, nil
}

// Check checks the answer to SignIn and returns the user it belongs to.
func (s *Service) Check(ctx context.Context, session Session, answer []byte) (*store.User, error) {
	parsed, err := protocol.ParseCredentialRequestResponseBytes(answer)
	if err != nil || s.web == nil {
		return nil, ErrRefused
	}
	list, err := s.query(ctx, `WHERE credential_id = ?`, b64.EncodeToString(parsed.RawID))
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrRefused
	}
	p := &list[0]
	known, err := p.record.credential()
	if err != nil {
		return nil, fmt.Errorf("Passkey %d: %w", p.ID, err)
	}
	// 1.x did not compare whether the key may be backed up, and some password managers change their mind
	known.Flags.BackupEligible = parsed.Response.AuthenticatorData.Flags.HasBackupEligible()
	// the name stored with the passkey counts, APP_KEY may be another one by now
	handle, err := b64.DecodeString(p.record.UserHandle)
	if err != nil {
		return nil, fmt.Errorf("Passkey %d: %w", p.ID, err)
	}
	used, err := s.web.ValidateDiscoverableLogin(func(_, _ []byte) (webauthn.User, error) {
		return &account{handle: handle, credentials: []webauthn.Credential{known}}, nil
	}, session, parsed)
	if err != nil || used.Authenticator.CloneWarning { // a counter that runs backwards means a copied key
		return nil, ErrRefused
	}
	p.record.update(used)
	raw, err := json.Marshal(p.record)
	if err != nil {
		return nil, err
	}
	var userID int64
	now := store.DBTime(s.now())
	err = s.store.DB.QueryRowContext(ctx, `UPDATE passkeys SET credential = ?, last_used_at = ?, updated_at = ? WHERE id = ? RETURNING user_id`,
		string(raw), now, now, p.ID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) { // removed in the meantime
		return nil, ErrRefused
	}
	if err != nil {
		return nil, err
	}
	return s.store.User(ctx, userID)
}
