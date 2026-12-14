<?php

namespace Tests\Feature;

use App\Models\User;
use CBOR\ByteStringObject;
use CBOR\MapItem;
use CBOR\MapObject;
use CBOR\NegativeIntegerObject;
use CBOR\TextStringObject;
use CBOR\UnsignedIntegerObject;
use Illuminate\Support\Facades\Log;
use Illuminate\Testing\TestResponse;
use Laravel\Passkeys\Passkey;
use OpenSSLAsymmetricKey;

/**
 * Passkeys end to end against a small software authenticator (ES256, attestation "none").
 */
class PasskeyTest extends FeatureTestCase
{
    private const ORIGIN = 'https://proxapps.example.com';

    private OpenSSLAsymmetricKey $key;

    private string $credentialId;

    protected function setUp(): void
    {
        parent::setUp();
        config(['passkeys.relying_party_id' => 'proxapps.example.com', 'passkeys.allowed_origins' => [self::ORIGIN]]);
        $this->key = openssl_pkey_new(['private_key_type' => OPENSSL_KEYTYPE_EC, 'curve_name' => 'prime256v1']);
        $this->credentialId = random_bytes(32);
    }

    private static function b64(string $bytes): string
    {
        return rtrim(strtr(base64_encode($bytes), '+/', '-_'), '=');
    }

    private static function clientData(string $type, string $challenge, string $origin): string
    {
        return json_encode(['type' => $type, 'challenge' => $challenge, 'origin' => $origin, 'crossOrigin' => false], JSON_UNESCAPED_SLASHES);
    }

    /** navigator.credentials.create() */
    private function create(array $options, string $origin = self::ORIGIN): array
    {
        $ec = openssl_pkey_get_details($this->key)['ec'];
        $cose = MapObject::create([
            MapItem::create(UnsignedIntegerObject::create(1), UnsignedIntegerObject::create(2)),
            MapItem::create(UnsignedIntegerObject::create(3), NegativeIntegerObject::create(-7)),
            MapItem::create(NegativeIntegerObject::create(-1), UnsignedIntegerObject::create(1)),
            MapItem::create(NegativeIntegerObject::create(-2), ByteStringObject::create(str_pad($ec['x'], 32, "\0", STR_PAD_LEFT))),
            MapItem::create(NegativeIntegerObject::create(-3), ByteStringObject::create(str_pad($ec['y'], 32, "\0", STR_PAD_LEFT))),
        ]);
        // flags: user present, user verified, attested credential data
        $authData = hash('sha256', $options['rp']['id'], true).chr(0x45).pack('N', 0)
            .str_repeat("\0", 16).pack('n', strlen($this->credentialId)).$this->credentialId.$cose;
        $attestation = MapObject::create([
            MapItem::create(TextStringObject::create('fmt'), TextStringObject::create('none')),
            MapItem::create(TextStringObject::create('attStmt'), MapObject::create()),
            MapItem::create(TextStringObject::create('authData'), ByteStringObject::create($authData)),
        ]);

        return $this->credential([
            'clientDataJSON' => self::b64(self::clientData('webauthn.create', $options['challenge'], $origin)),
            'attestationObject' => self::b64((string) $attestation),
        ]);
    }

    /** navigator.credentials.get() */
    private function assertion(array $options, User $user, string $origin = self::ORIGIN, int $flags = 0x05): array
    {
        $client = self::clientData('webauthn.get', $options['challenge'], $origin);
        $authData = hash('sha256', $options['rpId'], true).chr($flags).pack('N', 0);
        openssl_sign($authData.hash('sha256', $client, true), $signature, $this->key, OPENSSL_ALGO_SHA256);

        return $this->credential([
            'clientDataJSON' => self::b64($client), 'authenticatorData' => self::b64($authData),
            'signature' => self::b64($signature), 'userHandle' => self::b64($user->getPasskeyUserHandle()),
        ]);
    }

    private function credential(array $response): array
    {
        return ['id' => self::b64($this->credentialId), 'rawId' => self::b64($this->credentialId), 'type' => 'public-key', 'response' => $response, 'clientExtensionResults' => []];
    }

    private function register(User $user, string $origin = self::ORIGIN): TestResponse
    {
        $this->actingAs($user);
        $this->postJson('/profile/confirm', ['password' => 'correct-horse'])->assertNoContent();
        $options = $this->getJson('/user/passkeys/options')->assertOk()->json('options');

        return $this->postJson('/user/passkeys', ['name' => 'MacBook', 'credential' => $this->create($options, $origin)]);
    }

    private function user(): User
    {
        return User::factory()->create(['username' => 'admin', 'password' => 'correct-horse']);
    }

    private function signedOutWithPasskey(): User
    {
        $user = $this->user();
        $this->register($user)->assertOk();
        $this->post('/logout');
        $this->assertGuest();

        return $user;
    }

    public function test_adding_a_passkey_needs_the_password_again(): void
    {
        $this->actingAs($this->user());

        $this->getJson('/user/passkeys/options')->assertStatus(423);
        $this->postJson('/user/passkeys', ['name' => 'x'])->assertStatus(423);
        $this->get('/user/passkeys/options')->assertRedirect(route('profile.edit'));
        $this->postJson('/profile/confirm', ['password' => 'wrong'])->assertJsonValidationErrors(['password' => 'Das Passwort ist falsch.']);
        $this->getJson('/user/passkeys/options')->assertStatus(423);

        $this->postJson('/profile/confirm', ['password' => 'correct-horse'])->assertNoContent();
        $options = $this->getJson('/user/passkeys/options')->assertOk()->json('options');
        $this->assertSame(['proxapps.example.com', 'admin', 'admin'], [$options['rp']['id'], $options['user']['name'], $options['user']['displayName']]);
        $this->assertSame(['required', 'required'], [$options['authenticatorSelection']['residentKey'], $options['authenticatorSelection']['userVerification']]);
    }

    public function test_confirming_the_password_is_rate_limited(): void
    {
        $this->actingAs($this->user());
        for ($i = 0; $i < 8; $i++) {
            $this->postJson('/profile/confirm', ['password' => 'wrong'])->assertStatus(422);
        }
        $this->postJson('/profile/confirm', ['password' => 'correct-horse'])->assertStatus(429);
        $this->getJson('/user/passkeys/options')->assertStatus(423);
    }

    public function test_register_then_sign_in_without_a_password(): void
    {
        $user = $this->user();
        $this->get('/login')->assertOk()->assertDontSee('data-passkey-login', false);

        $this->register($user)->assertOk();
        $this->get('/profile')->assertOk()->assertSee('MacBook')->assertSee('noch nicht benutzt');
        $this->post('/logout');

        $this->get('/login')->assertOk()->assertSee('Mit Passkey anmelden')->assertDontSee('username webauthn', false);
        $this->get('/apps')->assertRedirect(route('login'));
        $options = $this->getJson('/passkeys/login/options')->assertOk()->json('options');
        $this->assertArrayNotHasKey('user', $options);
        $credential = $this->assertion($options, $user);
        $this->postJson('/passkeys/login', ['credential' => $credential])->assertOk()->assertJson(['redirect' => url('/apps')]);
        $this->assertAuthenticatedAs($user);
        $this->assertNotNull(Passkey::query()->sole()->last_used_at);

        // the same answer does not work a second time
        $this->post('/logout');
        $this->postJson('/passkeys/login', ['credential' => $credential])->assertStatus(422);
        $this->getJson('/passkeys/login/options');
        $this->postJson('/passkeys/login', ['credential' => $credential])->assertStatus(422);
        $this->assertGuest();
    }

    public function test_remember_works_with_a_passkey(): void
    {
        $user = $this->signedOutWithPasskey();
        $options = $this->getJson('/passkeys/login/options')->json('options');

        $this->postJson('/passkeys/login', ['credential' => $this->assertion($options, $user), 'remember' => true])
            ->assertOk()->assertCookie(auth()->guard('web')->getRecallerName());
    }

    public function test_wrong_address_missing_verification_and_foreign_keys_are_refused(): void
    {
        $user = $this->signedOutWithPasskey();
        $options = fn () => $this->getJson('/passkeys/login/options')->json('options');

        $this->postJson('/passkeys/login', ['credential' => $this->assertion($options(), $user, 'https://evil.example.com')])->assertStatus(422);
        // only present (tapped), without fingerprint, face or PIN
        $this->postJson('/passkeys/login', ['credential' => $this->assertion($options(), $user, flags: 0x01)])->assertStatus(422);
        // right id, other private key
        $this->key = openssl_pkey_new(['private_key_type' => OPENSSL_KEYTYPE_EC, 'curve_name' => 'prime256v1']);
        $this->postJson('/passkeys/login', ['credential' => $this->assertion($options(), $user)])->assertStatus(422);
        $this->credentialId = random_bytes(32);
        $this->postJson('/passkeys/login', ['credential' => $this->assertion($options(), $user)])->assertStatus(422);
        $this->assertGuest();
    }

    public function test_registering_from_another_address_is_refused(): void
    {
        Log::spy();
        $this->register($this->user(), 'https://evil.example.com')->assertStatus(422);
        $this->assertSame(0, Passkey::query()->count());
        Log::shouldNotHaveReceived('error');
    }

    public function test_only_the_owner_removes_a_passkey_and_it_stops_working(): void
    {
        $user = $this->user();
        $this->register($user)->assertOk();
        $id = Passkey::query()->sole()->id;

        $this->actingAs(User::factory()->create(['password' => 'correct-horse']));
        $this->postJson('/profile/confirm', ['password' => 'correct-horse'])->assertNoContent();
        $this->deleteJson('/user/passkeys/'.$id)->assertForbidden();

        $this->actingAs($user);
        $this->deleteJson('/user/passkeys/'.$id)->assertSuccessful();
        $this->post('/logout');
        $options = $this->getJson('/passkeys/login/options')->json('options');
        $this->postJson('/passkeys/login', ['credential' => $this->assertion($options, $user)])->assertStatus(422);
        $this->assertGuest();
    }

    public function test_the_address_comes_from_app_url_without_path_and_default_port(): void
    {
        $before = $_ENV['APP_URL'] ?? null;
        try {
            foreach (['https://ProxApps.example.com/' => ['proxapps.example.com', 'https://proxapps.example.com'],
                'https://proxapps.example.com:443' => ['proxapps.example.com', 'https://proxapps.example.com'],
                'http://localhost:8080' => ['localhost', 'http://localhost:8080']] as $url => $expected) {
                $_ENV['APP_URL'] = $_SERVER['APP_URL'] = $url;
                $config = require config_path('passkeys.php');
                $this->assertSame($expected, [$config['relying_party_id'], $config['allowed_origins'][0]]);
            }
        } finally {
            unset($_ENV['APP_URL'], $_SERVER['APP_URL']);
            if ($before !== null) {
                $_ENV['APP_URL'] = $_SERVER['APP_URL'] = $before;
            }
        }
    }

    public function test_without_an_https_address_the_page_explains_instead_of_failing(): void
    {
        config(['passkeys.relying_party_id' => '192.0.2.10', 'passkeys.allowed_origins' => ['http://192.0.2.10:8080']]);
        $this->actingAs($this->user());

        // the reason (domain with HTTPS needed) comes from resources/js/passkeys.js
        $this->get('/profile')->assertOk()->assertSee('data-passkey-hint', false)
            ->assertSee('192.0.2.10:8080', false);
    }

    public function test_core_mode_has_no_passkey_routes(): void
    {
        $user = $this->signedOutWithPasskey();
        config(['pk95proxapps.core.enabled' => true]);

        $this->getJson('/passkeys/login/options')->assertNotFound();
        $this->actingAs($user)->getJson('/user/passkeys/options')->assertNotFound();
    }
}
