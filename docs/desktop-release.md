# Desktop packaging & auto-update

Danmo Novel ships a Tauri 2 desktop shell that embeds the Vue UI and spawns the Go API as a sidecar on `127.0.0.1:7804`.

## Local pack

```bash
# macOS (arm64/x86_64 host)
make pack-macos-desktop RELEASE_VERSION=0.1.0

# Linux x86_64
make pack-linux-desktop RELEASE_VERSION=0.1.0

# Windows x86_64 (Git Bash / MSYS)
make pack-windows-desktop RELEASE_VERSION=0.1.0
```

Artifacts land in `out/desktop/bundle/` (DMG / AppImage+deb / NSIS).

For updater signatures, place the private key at `desktop/src-tauri/keys/updater.key` (gitignored) or set:

- `TAURI_SIGNING_PRIVATE_KEY`
- `TAURI_SIGNING_PRIVATE_KEY_PASSWORD` (optional; empty if key has no password)

Generate a new keypair:

```bash
cd desktop && npx tauri signer generate -w src-tauri/keys/updater.key
# put the printed public key into desktop/src-tauri/tauri.conf.json → plugins.updater.pubkey
```

## CI release

Push a tag `v*` (or run **Build Release Artifacts** workflow dispatch). The workflow:

1. Builds macOS / Linux / Windows desktop packages
2. Signs updater payloads when `TAURI_SIGNING_PRIVATE_KEY` is set
3. Signs macOS bundles with Developer ID and notarizes them when the `APPLE_*` secrets are set
4. Uploads GitHub Release assets and writes `latest.json`

Required repo secrets (all optional except the updater key if you want auto-update):

| Secret | Purpose |
|--------|---------|
| `TAURI_SIGNING_PRIVATE_KEY` | Minisign private key (one-line base64 contents of `updater.key`) |
| `TAURI_SIGNING_PRIVATE_KEY_PASSWORD` | Optional password |
| `APPLE_CERTIFICATE` | Developer ID Application `.p12`, single-line base64 |
| `APPLE_CERTIFICATE_PASSWORD` | Password used when exporting the `.p12` |
| `APPLE_SIGNING_IDENTITY` | e.g. `Developer ID Application: Foo (TEAMID)` — must match the cert CN |
| `APPLE_ID` | Apple ID email for notarization |
| `APPLE_PASSWORD` | App-specific password (`abcd-efgh-ijkl-mnop`) |
| `APPLE_TEAM_ID` | 10-character Team ID |

Set them all interactively — no p12 file needed, the certificate is exported straight from
your login keychain:

```bash
make set-release-secrets
# or
scripts/gh_set_release_secrets.sh
```

The script reads `CN` from the keychain identity for `APPLE_SIGNING_IDENTITY`, `OU` (or the
trailing `(TEAMID)` in the CN) for `APPLE_TEAM_ID`, and exports the identity as a p12 with a
random password for `APPLE_CERTIFICATE` — so you only type your Apple ID and app-specific
password. If the identity is not in the keychain, pass `--p12 <path>` instead.

Without the `APPLE_*` secrets the macOS job still builds — the bundle is ad-hoc signed, so
the DMG ships with right-click-to-open instructions and the app is not distributable.

Signing flow on macOS (`scripts/pack_desktop_macos.sh`):

- `scripts/ci_import_apple_cert.sh` imports the p12 into a throwaway keychain on the runner.
- The Go sidecar is signed **before** `tauri build`, because Tauri copies it into
  `Contents/MacOS/`; touching a binary inside a signed bundle afterwards invalidates the
  signature (the "app is damaged" failure mode). Ad-hoc (no-cert) builds sign the sidecar
  ad-hoc too.
- The desktop shell copies the sidecar into `~/.danmo-novel/bin` before running it. Because
  `fs::copy` keeps macOS extended attributes, that copy used to inherit `com.apple.quarantine`
  from a downloaded `.app` and macOS then blocked the helper as untrusted. The shell now
  strips the quarantine flag from its runtime copy on every launch.
- After the build the signature is verified (`codesign --verify --deep --strict`) and the
  job fails if it is not a Developer ID signature.
- Our custom DMG (with the Chinese install notes) is built after Tauri's own, so it is
  notarized and stapled separately.

Tauri notarizes the `.app` inside `tauri build`. Apple's notary queue is the slow part:
the build itself takes ~4 minutes, while app notarization has been observed taking 33
minutes. The macOS job is capped at 90 minutes for that reason — do not read a long
"Build macOS desktop" step as a hang until it passes that.

Updater endpoint (clients poll this):

`https://github.com/danmo-ai/danmo-novel/releases/latest/download/latest.json`

## Self-upgrade (in-app)

The desktop app upgrades itself through `tauri-plugin-updater`; nothing extra to install.

| Entry point | Behaviour |
|---|---|
| Version badge in the top bar | Click = check. When an update exists the badge turns accent-coloured with a dot and the tooltip names the new version; click again to confirm, download, install and relaunch. |
| Settings → 版本 | Same check/install buttons, plus update notes, a download progress bar and the error message. |
| App start | One silent check ~2.5 s after launch. A failure stays quiet (offline / GitHub unreachable) so it never blocks the bookshelf. |

Flow details:

- Nothing installs without an explicit click, and the confirm dialog lists the release notes — installing restarts the app, which must not happen mid-chapter.
- Browser builds have no updater; `isTauriRuntime()` short-circuits and the version badge stays a label.
- `latest.json` urls must equal the uploaded asset names. GitHub rewrites spaces to dots, which is why the publish job renames space-containing artifacts before generating the manifest (`Normalize artifact names`).
- Payloads are verified with minisign against `plugins.updater.pubkey`. If the release was signed with a different key than the app trusts, every client silently rejects the update — check that `updater.key.pub` equals the `pubkey` in `tauri.conf.json` (the secrets script warns about this).

To verify a published payload yourself, decompress the `.sig` and check the ED25519 signature over `BLAKE2b-512(file)` using the `pubkey` from `tauri.conf.json`.

Multiple endpoints are supported — Tauri tries them in order, so a mirror can be prepended for networks where GitHub is slow. Only `https` endpoints are allowed by default.

## Dev desktop

```bash
make dev-desktop
```

Starts the Go backend via scripts and launches Tauri with Vite HMR. Set `SKIP_BACKEND=1` to attach an external debugger on `:7804`.
