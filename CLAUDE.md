# ProxApps

Go program (templ, SQLite, Tailwind 4 via Vite) that deploys apps (catalog/<id>/app.yaml + install.sh)
as Debian LXC containers on Proxmox VE. The pages talk to Livewire's browser script (internal/live).
UI follows the DokuVault design (~/code/dokumentation-os). The last PHP version is the tag v1.7.0.

- Run tests: `go test -race ./...`
- Format: `gofmt -w main.go internal`
- Build assets: `npm run build` (before building the program, which embeds them)
- After changing `*.templ`: `go run github.com/a-h/templ/cmd/templ@v0.3.1118 generate`, commit the result
- UI language: German. Code/comments: English.
- The Proxmox host `<proxmox-host>` is production (the real address is in the git-ignored `CLAUDE.local.md`): only ever create new containers tagged `pk95proxapps` (older ones: `proxapps`); never touch others.
