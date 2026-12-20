# PK95 ProxApps

PK95 ProxApps rollt Apps per Klick als **Debian-LXC** auf deinem **Proxmox VE** aus, auf einem
Einzelserver oder im Cluster. Gedacht ist es für Homelab und kleine Firmennetze: Nextcloud, Vaultwarden,
Paperless-ngx & Co. laufen danach je in einem eigenen Container und werden zentral aktualisiert.

Teil von PK95 – läuft eigenständig oder unter [PK95 Core](https://github.com/PhilippKuhlmann/pk95core). Mehr auf [pk95.de](https://pk95.de/produkte/proxapps/). Online ausprobieren: [Demo](https://proxapps.demo.pk95.de/) mit Beispieldaten, sie setzt sich jede volle Stunde zurück.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/overview-dark.png">
  <img alt="PK95 ProxApps: Übersicht mit Proxmox-Verbindung, letzten Deployments und App-Katalog" src="docs/screenshots/overview-light.png">
</picture>

## Funktionen

- **App-Katalog** mit 12 Apps, unbeaufsichtigt eingerichtet: AdGuard Home, authentik, BookStack,
  Forgejo, Immich, Jellyfin, Nextcloud AIO, Node-RED, Paperless-ngx, RustDesk Server, Stirling-PDF und
  Vaultwarden. Admin-Konto und Ports sind gesetzt, kein Einrichtungsassistent.
- **Deploy-Formular**: Node, Speicher, Debian-Vorlage (wird bei Bedarf geladen) und Bridge/VLAN
  wählen. Empfohlene Ressourcen sind vorbelegt und anpassbar. VMID und IP werden live gegen alle Gäste
  und per Ping geprüft.
- **IP → VMID**: Das Muster `{o3}{o4:03}` macht aus `192.0.2.55` die VMID `2055`. Es ist unter
  **Einstellungen** oder pro Netzwerkprofil änderbar (Platzhalter `{vlan}`, `{o1}`…`{o4}`, `{o4:03}`).
- **Netzwerkprofile** (Bridge, VLAN, Netz, Gateway, DNS, Suchdomain, IP-Pool) schlagen die nächste
  freie IP vor.
- **Live-Protokoll** jedes Deployments: Prüfungen → Vorlage → Anlegen → Start → SSH → Grundsystem →
  App → Funktionsprüfung.
- **Ergebnisseite** mit Zugangs-URL, Benutzer und Passwort (nur auf Klick sichtbar), dazu
  Start/Stopp/Neustart/Entfernen und „Erneut ausrollen“.
- **Zentrale Updates** für App und Debian-Pakete, mit Proxmox-Snapshot vorher und automatischem
  Zurückrollen bei Fehlern; optional in einem nächtlichen Update-Fenster. Details:
  [docs/updates.md](docs/updates.md).
- **Proxmox-Verbindungen** per API-Token mit festgepinntem TLS-Fingerabdruck. Optional beschränkt ein
  **Ressourcenpool** die Schreibrechte: [docs/proxmox-token.md](docs/proxmox-token.md).
- **Sicherheitsnetz**: ProxApps startet, stoppt oder löscht nur Container, die den Tag `pk95proxapps` *und*
  den erwarteten Hostnamen tragen.
- **Eigene Apps**: ein Ordner mit `app.yaml` und `install.sh` genügt:
  [docs/eigene-apps.md](docs/eigene-apps.md).

## Screenshots

Oben läuft PK95 ProxApps unter PK95 Core, hier die eigene Weboberfläche ohne Core. Beide haben dasselbe Design
(PK95 UI-Kit): Leiste oben, Seitenleiste, hell und dunkel.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/apps-dark.png">
  <img alt="PK95 ProxApps: App-Katalog" src="docs/screenshots/apps-light.png">
</picture>

*App-Katalog: jede App mit Kategorie, empfohlenen Ressourcen und Debian-Vorlage.*

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/deployments-dark.png">
  <img alt="PK95 ProxApps: Deployments" src="docs/screenshots/deployments-light.png">
</picture>

*Deployments: laufende Installation mit Schritt-Anzeige, alle aktiven Apps mit IP und VMID, darunter der Verlauf.*

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/updates-dark.png">
  <img alt="PK95 ProxApps: Updates" src="docs/screenshots/updates-light.png">
</picture>

*Updates: App-Version und Debian-Pakete pro Container, Update-Fenster und Snapshot-Regeln.*

## Installation über PK95 Core (empfohlen)

1. PK95 Core installieren: ein Befehl auf dem Proxmox-Host, siehe
   [PK95 Core → Installation](https://github.com/PhilippKuhlmann/pk95core#installation).
2. In Core links auf **Apps** gehen, unter **Verfügbar** bei „PK95 ProxApps“ auf **Installieren**
   klicken.
3. Einen API-Token in Proxmox anlegen. Am sichersten mit eigenem Pool und minimalen Rechten, siehe
   [docs/proxmox-token.md](docs/proxmox-token.md).
4. In Core links unter **PK95 ProxApps → Proxmox-Verbindungen** auf **Neu** klicken und eintragen:
   **Adresse** (z. B. `https://192.0.2.2:8006`), **Token-ID** (z. B. `pk95proxapps@pve!deploy`),
   **Token-Secret** und optional den **Ressourcenpool**. Unter **TLS-Zertifikat** „Fingerabdruck
   festpinnen“ wählen, **Fingerabdruck abrufen**, mit dem Zertifikat in Proxmox vergleichen und
   **Übernehmen**. Dann **Prüfen & anlegen**.
5. Optional unter **PK95 ProxApps → Einstellungen** mit **Neues Profil** ein Netzwerkprofil anlegen
   (Bridge, VLAN, Gateway, IP-Pool). Dann schlägt das Deploy-Formular IP und VMID vor.
6. Unter **PK95 ProxApps → App-Katalog** bei einer App auf **Ausrollen** klicken.

Core lädt das Image `ghcr.io/philippkuhlmann/pk95-proxapps`, startet den Container im Core-LXC, spricht
über die API mit ihm und zeigt die Seiten von ProxApps (Start, App-Katalog, Deployments, Updates,
Proxmox-Verbindungen, Einstellungen) in der Seitenleiste. Ein eigenes Konto oder eine eigene
Anmeldung hat ProxApps unter Core nicht. Gibst du beim Ausrollen eine Subdomain an, legt Core danach den
Eintrag in PK95 Proxy und die Überwachung in PK95 Uptime an, sofern diese Apps installiert sind.
Updates von ProxApps selbst laufen unter **Apps** oder automatisch nach der Update-Richtlinie.

Voraussetzung: Der Core-LXC erreicht die Proxmox-API (Port 8006) und per SSH (Port 22) die IPs der neuen
Container. Eigene Ports oder eine eigene IP braucht ProxApps nicht.

## Eigenständig installieren (ohne Core)

ProxApps hat eine eigene Weboberfläche mit Anmeldung und läuft auch ohne Core.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/login-dark.png">
  <img alt="PK95 ProxApps: Anmeldung der eigenen Weboberfläche" src="docs/screenshots/login-light.png">
</picture>

Nach der Anmeldung dieselben Seiten wie unter Core, in der eigenen Oberfläche:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/standalone-overview-dark.png">
  <img alt="PK95 ProxApps eigenständig: Start mit Proxmox-Verbindung, Auslastung der Nodes, letzten Deployments und App-Katalog" src="docs/screenshots/standalone-overview-light.png">
</picture>

*Start: Proxmox-Verbindung mit Auslastung der Nodes, letzte Deployments und App-Katalog.*

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/standalone-apps-dark.png">
  <img alt="PK95 ProxApps eigenständig: App-Katalog" src="docs/screenshots/standalone-apps-light.png">
</picture>

*App-Katalog mit Kategorie und empfohlenen Ressourcen je App.*

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/standalone-updates-dark.png">
  <img alt="PK95 ProxApps eigenständig: Updates" src="docs/screenshots/standalone-updates-light.png">
</picture>

*Updates: App-Versionen und ausstehende Debian-Pakete je Container, mit Update-Fenster und Snapshot-Regeln.*

**Voraussetzungen**
- Linux-Host mit Docker und Docker Compose, x86-64 (`linux/amd64`). 1–2 vCPU und 1–2 GB RAM reichen.
- Der Host erreicht die Proxmox-API (Port 8006) und per SSH (Port 22) die IPs der neuen Container.
- Port 8080 frei für die Weboberfläche. Normales Bridge-Netz, kein Host-Netz nötig.

**`compose.yaml`**

```yaml
services:
  proxapps:
    image: ghcr.io/philippkuhlmann/pk95-proxapps:2.0.0
    container_name: pk95-proxapps
    restart: unless-stopped
    ports:
      - "8080:8080"
    volumes:
      - proxapps-storage:/app/storage
    environment:
      APP_URL: "http://192.0.2.10:8080"   # Adresse, unter der du ProxApps aufrufst
      TZ: Europe/Berlin
      # Nur hinter einem Reverse-Proxy mit TLS:
      # APP_URL: "https://proxapps.example.com"
      # SESSION_SECURE_COOKIE: "true"
      # TRUSTED_PROXIES: "192.0.2.1"

volumes:
  proxapps-storage:
```

```bash
docker compose up -d
docker compose logs proxapps | grep Einrichtungscode
```

**Erster Start**
1. `http://192.0.2.10:8080` öffnen. Die Seite **Ersteinrichtung** fragt nach dem einmaligen
   Einrichtungscode aus dem Container-Log (Zeile `==> Einrichtungscode: …`) und legt das Admin-Konto
   an. So kann niemand sonst im Netz das Konto zwischen Start und erster Anmeldung übernehmen.
2. Unter **Proxmox-Verbindungen → Neu** die Verbindung anlegen, wie in
   [docs/proxmox-token.md](docs/proxmox-token.md) beschrieben.
3. Optional unter **Einstellungen** ein Netzwerkprofil anlegen, dann im **App-Katalog** ausrollen.

**Passkeys:** Im Benutzermenü unter **Passwort und Passkeys** legst du Passkeys an und meldest dich dann per
Fingerabdruck, Gesicht oder Geräte-PIN an; das Passwort bleibt als Ersatz gültig. Passkeys gelten nur unter
der Adresse aus `APP_URL`, und die braucht eine Domain mit HTTPS, z. B. `https://proxapps.example.com` hinter
einem Reverse-Proxy. Unter einer IP-Adresse zeigt die Seite stattdessen einen Hinweis.

**Daten:** Alles Persistente liegt im Volume `proxapps-storage` unter `/app/storage`: SQLite-Datenbank,
Anwendungsschlüssel (`app.key`, verschlüsselt Token-Secrets und Passwörter) und das SSH-Schlüsselpaar des
Deployers. Ohne `app.key` sind gespeicherte Secrets nicht mehr lesbar.

**Update:**

```bash
docker compose pull && docker compose up -d
```

Vorher in `compose.yaml` den Image-Tag auf die neue Version setzen. Migrationen laufen beim Start
automatisch.

**Von 1.x auf 2.0:** Version 2.0 übernimmt alle Daten und ergänzt die Datenbank nur. Vor der ersten Änderung
legt sie eine Kopie als `database-vor-2.0.sqlite` daneben ab. Zurück geht es mit dem Image-Tag `1.7.0`: 1.7 liest
auch, was mit 2.0 dazugekommen ist. Die Befehle `php artisan …` gibt es in 2.0 nicht mehr.

**Sicherung:** das ganze Volume sichern, am besten bei gestopptem Container. Compose stellt dem
Volume-Namen den Projektnamen voran (`docker volume ls` zeigt ihn), z. B.:

```bash
docker compose stop
docker run --rm -v proxapps_proxapps-storage:/data -v "$PWD":/backup alpine \
  tar czf /backup/pk95proxapps-storage.tar.gz -C /data .
docker compose start
```

## Demo

Mit `PK95_DEMO=1` startet ProxApps als Demo, ganz ohne Proxmox:

```bash
docker run --rm -p 8080:8080 -e PK95_DEMO=1 ghcr.io/philippkuhlmann/pk95-proxapps:2.0.0
```

Anmeldung mit Benutzer `demo` und Passwort `pk95-demo-2026` (die Anmeldeseite zeigt beides an).

- Die Demo zeigt einen Beispiel-Cluster „Musterstadt“ mit zwei Nodes, Netzprofilen und einigen
  ausgerollten Apps samt Updates und Snapshots, mit denselben Werten wie die Demo von PK95 Core
  (Muster GmbH, LAN 192.168.10.0/24).
- Die Demo ist schreibgeschützt: Ansehen, Suchen, Filtern und Formulare ausfüllen geht, aber
  Speichern, Löschen, Ausrollen, Updates und Container-Aktionen meldet sie mit „In der Demo nicht
  möglich.“ Das gilt automatisch für jede Aktion, die nicht ausdrücklich als harmlos markiert ist.
- Nichts verlässt den Container: keine Anfrage an Proxmox, kein SSH, kein Ping ins Netz.
- Jeder Start beginnt frisch: Datenbank und Schlüssel liegen in einem temporären Verzeichnis, nie im
  Volume. Unter PK95 Core hat die Variable keine Wirkung.

## Konfiguration

Weitere Umgebungsvariablen (alle optional):

| Variable | Standard | Bedeutung |
|---|---|---|
| `APP_URL` | `http://localhost` | Adresse der Weboberfläche, für Links und Weiterleitungen |
| `TZ` | – | Zeitzone, z. B. `Europe/Berlin` |
| `SESSION_SECURE_COOKIE` | – | `true` hinter einem Reverse-Proxy mit TLS |
| `TRUSTED_PROXIES` | leer | IPs der Reverse-Proxys (kommagetrennt), deren `X-Forwarded-*`-Header gelten |
| `PK95PROXAPPS_CATALOG` | mitgelieferter Katalog | Pfad zu einem eigenen Katalog, siehe [docs/eigene-apps.md](docs/eigene-apps.md) |
| `APP_KEY` | aus `app.key` im Volume | Anwendungsschlüssel; nur setzen, wenn du ihn selbst verwaltest |
| `PK95_DEMO` | – | `1` startet die Demo (siehe oben) |

Die Variablen `PK95_CORE_MODE`, `PK95_CORE_URL` und `PK95_CORE_TOKEN` setzt PK95 Core selbst; im
Betrieb ohne Core bleiben sie leer.

## Entwicklung

Ein Programm in Go mit [templ](https://templ.guide)-Vorlagen, Tailwind 4 (Vite) und SQLite. Die Seiten sprechen
mit dem Browser-Skript von Livewire und Alpine (`internal/live`). 1.x war in PHP geschrieben;
sein Code steht unter dem Tag `v1.7.0`.

```bash
npm install && npm run build
PK95_DEMO=1 PK95PROXAPPS_LISTEN=127.0.0.1:8080 go run .
go test -race ./...
gofmt -l main.go internal
```

- `main.go` startet das Programm, `internal/` enthält Seiten, API, Bereitstellung, Updates und die Anbindung an Proxmox.
  `catalog/` sind die Apps, `resources/` Stile, Skripte und die Grundeinrichtung eines Containers.
- Ohne Proxmox entwickeln: `go run ./internal/pvetest/devserver` startet mit Beispieldaten und einem
  nachgebauten Cluster auf 127.0.0.1:8095.
- `sh tools/upgrade/ci.sh <Image von 1.x> <Image von 2.0>` prüft Umstieg und Rückweg mit beiden Programmen und
  erfundenen Daten (braucht Docker unter Linux); in der CI läuft das bei jedem Pull Request. `old.php` läuft dabei im
  Image von 1.x und ist die einzige PHP-Datei hier.
- Nach Änderungen an `*.templ` die Go-Dateien neu erzeugen und mit einchecken:
  `go run github.com/a-h/templ/cmd/templ@v0.3.1118 generate`.
- Image aus dem Quellcode bauen: `docker compose up -d --build` mit der `docker-compose.yml` im Repo.
  Sie baut mit `network: host`, damit Paket-Downloads bei einer Uplink-MTU unter 1500 (z. B. PPPoE)
  nicht abbrechen.
- Neue Katalog-Apps: [docs/eigene-apps.md](docs/eigene-apps.md). Die CI prüft alle Skripte mit shellcheck
  und rollt einen Teil der Apps in einem Smoke-Test aus (`.github/workflows/catalog.yml`).

## Lizenz

PK95 ProxApps ist freie Software unter der [GNU Affero General Public License, Version 3](LICENSE)
(AGPL-3.0-only), Copyright © 2026 Philipp Kuhlmann. Du darfst es nutzen, ändern und weitergeben. Gibst du es weiter
oder bietest du eine geänderte Version über ein Netzwerk an, gehört der Quellcode unter derselben Lizenz dazu.
Mitgelieferte Bibliotheken, Schriften und Daten behalten ihre eigenen Lizenzen.
