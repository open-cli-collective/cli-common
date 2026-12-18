# Working with Distribution

This document is the family-wide standard for **getting a built binary to end
users** — the goreleaser build, the pre-publish safety gate, the artifact
naming, and the package channels. It begins where `release.md` ends: a version
tag exists and `release.yml` has fired.

This is **normative for new CLIs.** It supersedes the older root-level guides
`platform-distribution.md` and `linux-distribution.md`, which are stale
(anchored on `confluence-cli PR #96`, since folded into `atlassian-cli`).

Companion pillars:
- `release.md` — mints the tag this doc consumes. **This doc defers to
  `release.md` for the tag/version contract** and never re-defines it.
- `repo-layout.md` — owns `.goreleaser.*` placement and the Go-version the build
  uses.
- `working-with-secrets.md` §1.4 — the credstore Keychain backend that makes the
  §2 CGO gate load-bearing.

**The kept channels:** macOS Homebrew (cask), Windows winget, Windows
chocolatey, Linux apt/`.deb`, Linux rpm, and Arch Linux/pacman. **Snap is being decommissioned (§7).**

---

## §1 goreleaser build matrix

The build produces **six binaries**: `{darwin, linux, windows} × {amd64,
arm64}`. Archives are `tar.gz` (Unix) and `zip` (Windows).

The **CGO split** is mandatory for any CLI using the credstore Keychain backend:

- **darwin** build IDs set `CGO_ENABLED=1` (links `Security.framework` for
  Keychain).
- **linux + windows** build IDs set `CGO_ENABLED=0` (static, pure-Go keyring
  backends).

This split is the single most error-prone part of the goreleaser config; CI
exercises all three OSes pre-merge (`ci.md` §4) and §2 verifies darwin at
release.

---

## §2 The CGO-darwin pre-publish verification gate

Before publishing darwin artifacts, `release.yml` MUST verify the macOS build
actually has working Keychain support — two checks, both observed in
`slack-chat-api`/`newrelic-cli` and both required:

1. **Link check** — `otool -L` the amd64 binary and confirm it is dynamically
   linked against `/System/Library/Frameworks/Security.framework`; fail the
   release if absent.
2. **Functional check** — run the arm64 binary in a hermetic
   `HOME`/`XDG_CONFIG_HOME` (with `<SERVICE>_KEYRING_BACKEND` unset) and assert
   the keyring resolves to Keychain. The command and assertions are
   **manifest-driven** — the identity manifest's `keychain_probe` (§8), not
   hardcoded: `slck`/`nrq` run `<bin> --output json config show` and assert
   `.backend == "keychain"` and `.backend_source == "auto"` (the JSON field is
   `backend_source`, not `source`); `atlassian-cli` text-greps `config show`. A
   CLI whose `config show` can't surface the backend declares its own probe in
   the manifest.

**Runner:** a single Apple Silicon macOS runner satisfies both — `otool -L`
*statically inspects* the amd64 Mach-O (it reads the file, does not execute it,
so no Rosetta is needed) and the arm64 binary runs natively. No separate Intel
(`macos-13`) leg is required for this gate. Pin the runner to the current
known-good label (e.g. `macos-15`) rather than the moving `macos-latest`, as the
release workflows already do.

This is regression insurance from the credstore keyring saga: a silently
`CGO_ENABLED=0` darwin build compiles and passes tests but ships **without
Keychain support**, breaking every macOS user on upgrade. The link check proves
the symbol is bound; the functional check proves it actually resolves. Any CLI
using credstore's Keychain backend MUST gate the release on both.

---

## §2A macOS code-signing identity

macOS Keychain lets a binary read an item without a prompt only when two lists on
the item both accept it:

- The **ACL** names trusted applications and stores each one's **designated
  requirement (DR)**, re-checked against the calling binary on every access. An
  **ad-hoc-signed** binary (Go's linker ad-hoc-signs arm64; Homebrew ad-hoc-signs on
  install) has the DR `cdhash H"…"` — the literal content hash — so each build is a
  different application.
- The **partition list** names signing groups: `apple-tool:` for Apple's command-line
  tools, `teamid:<id>` for a binary signed with a TeamIdentifier, and `cdhash:<hash>`
  for a binary without one.

"Always Allow" adds the caller to both lists. A stable DR alone therefore does not
carry a grant across a rebuild: a binary without a TeamIdentifier, which includes
every self-signed release, gets a partition entry for that exact build. The next
release has a new hash and is not in the partition list, so a native read prompts
again and Always Allow adds another entry. Any CLI whose `keychain_probe` (§8)
selects the macOS Keychain backend has this problem.

By default, `credstore` reads secrets through the fixed, system-signed
`/usr/bin/security`, whose ACL entry and `apple-tool:` partition entry do not change
when the CLI does. Metadata, enumeration, writes and deletion stay native.

This works well for credentials that change infrequently. On a partitioned
keychain, [macOS replaces the partition ACL when it writes new secret data](https://github.com/apple-oss-distributions/Security/blob/main/OSX/libsecurity_keychain/lib/Item.cpp#L824-L852).
A native overwrite can remove `apple-tool:` even when the trusted application
list still includes `security` (see [#86](https://github.com/open-cli-collective/cli-common/issues/86)).

For an OAuth store where the same CLI reads and rotates its own tokens, set
`credstore.Options.KeychainNativeReads` on every open. The reader then has
the writer's identity across refreshes. An existing item can need approval
for the CLI itself, and a new build can need approval again. Run the CLI
interactively before scheduling jobs. The native path uses macOS prompt
handling without the helper's 60-second timeout.

For the default reader:

- A prompt naming `security` if either check fails. Always Allow can cover
  subsequent reads across upgrades until another write. Allow covers one read.
- The same one prompt again for an item a CLI creates natively, because a new item
  does not trust `security`. Native writes and deletes of an existing item still run
  as the CLI binary, so both lists apply to them.
- A read left waiting on an unanswered prompt fails after 60 seconds with an error
  that names the pending approval.

Normal CLI operation must not rewrite credentials with `security -i`; the dedicated
[`repair-macos-keychain-credentials.sh`](../scripts/repair-macos-keychain-credentials.sh)
script uses it only when repairing an existing item's ACL.

**Standard: sign every darwin binary at release time with the family's single
self-signed code-signing cert and a constant per-tool identifier.** That makes the DR
`identifier "org.open-cli-collective.<binary>" and certificate leaf = H"<cert hash>"`
— no `cdhash` — so the CLI's ACL entry keeps matching across rebuilds **as long as the
cert and identifier never change.** The partition list is not covered by this; only
reading through `security` removes the per-build prompt. No Apple Developer account,
no notarization: Homebrew binaries aren't quarantined and we establish a local
identity, not Gatekeeper trust — so `codesign` MUST omit `--timestamp` and
`--options runtime`.

**Invariants (unforgiving):**

- The signing **cert is generated once and reused forever.** Never generate a cert in
  CI — a fresh cert changes the leaf hash and re-breaks every existing grant.
- **Cert validity is long but finite.** The DR pins the leaf *hash*, not expiry, so an
  expired cert does **not** break existing grants — but `codesign` refuses to sign new
  builds with an expired cert. Replacing the cert is its only expiry remedy, and that
  new leaf hash re-breaks every grant (one re-prompt per user), so pick a long life up
  front and don't let it lapse mid-life (current cert expires 2036).
- The **identifier is `org.open-cli-collective.<binary>`, constant per tool across all
  versions.** Changing it changes the DR.

**Where the logic lives (centralized — a repo adds one line).** Signing MUST run inside
goreleaser's build lifecycle, in the per-build `hooks.post` (after each binary is
linked, **before** it is archived/checksummed — signing the loose `dist/` binary
afterward would leave the shipped tarball unsigned). The script, cert import, identifier
derivation, and DR verification are centralized in `open-cli-collective/.github`:
`actions/macos-codesign-setup` writes the canonical `codesign-darwin.sh` and exports
`CODESIGN_DARWIN_SCRIPT`; `actions/darwin-gate check-signature` enforces the DR. Each
darwin build adds exactly one byte-identical hook:

```yaml
    hooks:
      post:
        - cmd: bash -c 'f="${CODESIGN_DARWIN_SCRIPT:-}"; if [ -z "$f" ]; then echo "skip codesign (CODESIGN_DARWIN_SCRIPT unset, local build)"; exit 0; fi; [ -x "$f" ] || { echo "CODESIGN_DARWIN_SCRIPT not executable ($f)" >&2; exit 1; }; exec "$f" "$0" "$1"' "{{ .Path }}" "{{ .Os }}"
```

The hook uses the **absolute** `$CODESIGN_DARWIN_SCRIPT` (a build hook's CWD is the
build's `dir:`, e.g. `tools/cfl`, so a repo-relative path would miss) and is
**fail-loud**: env **unset** → skip (the local-build / opt-out path); env **set but the
script is missing or non-executable** → error and fail the build, rather than silently
shipping an unsigned binary in a release that intended to sign. Signing setup and `check-signature` enforcement
are both **self-gated on whether the cert secrets were passed** (`secrets.*` is not
available in `if:`, so the gate lives inside the composites, keyed on their inputs):
both off for a caller that hasn't opted in, both on the moment it passes the four
secrets — which keeps a rolling `@v1` bump from breaking untouched callers.

**Verification (the acceptance criterion).** `check-signature` parses **only** the
`designated => …` requirement line of `codesign -d -r-` and fails the release unless it
pins `certificate leaf = H"<MACOS_CERT_LEAF_SHA>"` and `identifier
"org.open-cli-collective.<binary>"` with **no** `cdhash`. Never grep the whole verbose
dump — a valid signature still prints `CDHash=` metadata, which is *not* the
requirement-language `cdhash`.

**Expect one final re-prompt per machine per tool** the first time a stable-signed build
replaces the old ad-hoc one (the Keychain item still holds the old ad-hoc DR); the user
grants once more and it then sticks. Note this in the release notes.

**Local builds sign with the developer's own Apple Development certificate.** A
binary built from a checkout with `make build` is ad-hoc signed by default, so every
rebuild is a new application and asks for Keychain access again. The family cert's
private key stays in CI: anyone holding it can mint binaries every user's Keychain
trusts. Instead, each Makefile target that produces a binary for a CLI that uses the
Keychain MUST call the byte-identical `sign-local` macro (repo-layout.md §4), which signs with the first valid
Apple Development certificate (free from Xcode > Settings > Accounts) under the
release identifier. That certificate carries a Team ID, so both the DR and the
`teamid:` partition entry stay the same from one build to the next and a single
Always Allow covers every later rebuild. In CI, off macOS, or with `LOCAL_CODESIGN=0` the
macro does nothing and prints nothing. Without a certificate, or when `codesign`
fails, it leaves the binary ad-hoc, prints a note or warning and keeps the build.
Only a missing binary (a wrong path in the Makefile) fails it. `LOCAL_CODESIGN_IDENTITY` picks another certificate by name or
SHA-1. A bare `go build` skips it, so build a CLI you will run against stored
credentials through `make`. A CLI whose reads go through `/usr/bin/security` gains
this for its own writes and deletes; a CLI that reads natively gains it for reads
too.

Signing moves a trust boundary: once a developer allows the signed binary, every
later local build gets that Keychain access without a prompt, whatever branch it
was built from. `LOCAL_CODESIGN=0` only helps when you trust the Makefile,
since a branch can change the macro or call `codesign` itself; build an unreviewed
branch with `go build` and only the keyring tags from
[working-with-secrets.md](working-with-secrets.md) §1.10, typed by hand, or on a
machine without your Apple Development certificate. Take no other flags from that
branch's Makefile: a `GOFLAGS` value such as `-toolexec` runs a program during the
build, and that program could sign the output.

```make
# sign-local(path,binary): on macOS outside CI, sign a local build with the
# developer's Apple Development certificate under the release identifier, so
# Keychain access by the binary itself keeps its grant across rebuilds.
# Skipped silently in CI, off macOS, or with LOCAL_CODESIGN=0; warns and keeps
# the build with no certificate or when codesign fails; fails on a missing
# binary. LOCAL_CODESIGN_IDENTITY picks a certificate by name or SHA-1.
# A signed build inherits earlier Keychain grants: build unreviewed code with
# `go build` and only the keyring tags the repo guide names, never flags taken
# from that branch's Makefile, which may also ignore LOCAL_CODESIGN=0.
# See cli-common docs/distribution.md.
define sign-local
@[ -f "$(1)" ] || { echo "error: $(1) not found; fix the path passed to sign-local" >&2; exit 1; }; \
if [ "$$(uname -s)" = Darwin ] && [ -z "$${CI:-}" ] && [ "$${LOCAL_CODESIGN:-1}" != 0 ]; then \
	id="$${LOCAL_CODESIGN_IDENTITY:-$$(security find-identity -v -p codesigning 2>/dev/null | awk '/"Apple Development: /{print $$2; exit}')}"; \
	if [ -z "$$id" ]; then echo "note: $(2) left ad-hoc signed (no Apple Development certificate)" >&2; \
	elif out=$$(codesign --force --timestamp=none --sign "$$id" --identifier "org.open-cli-collective.$(2)" "$(1)" 2>&1); then echo "signed $(2) as org.open-cli-collective.$(2)"; \
	else printf 'warning: could not sign %s, so macOS will ask for Keychain access again:\n%s\n' "$(2)" "$$out" >&2; fi; \
fi
endef
```

Call it after each `go build` with the output path and binary name, for example
`$(call sign-local,bin/mycli,mycli)`. A `go install` target asks the toolchain where the binary went:
`$(call sign-local,$$(go list -f '{{.Target}}' ./cmd/mycli),mycli)`.

---

### Pruning stale trusted applications

Run this optional maintenance tool on a Mac with Xcode Command Line Tools.
It scans **all generic and internet passwords** in the login keychain, including
other apps' entries. Pass `--keychain PATH` to select a different file instead.

```sh
scripts/prune-macos-keychain-acls.sh          # preview only
scripts/prune-macos-keychain-acls.sh --apply  # rescan and edit in place
```

The preview shows service names for generic passwords, application paths and
the validation result. Review it locally. Mount external volumes first and
avoid concurrent updates. An offline app can look like missing code, and a
binary at a different path may still satisfy the same signing requirement.

For each explicit absolute path, macOS checks the executable against the
stored trusted application. Only two results qualify for pruning.

| Result | Meaning |
|---|---|
| `errSecCSStaticCodeNotFound` (−67068) | macOS cannot find code at the recorded path. |
| `CSSMERR_CSP_VERIFY_FAILED` (−2147415734) | The code fails the stored identity check. |

The tool keeps valid grants, unknown validation results and opaque entries.
Age, version numbers and build directories play no role. The helper uses
legacy Security.framework APIs, including two functions from Apple's
[`SecTrustedApplicationPriv.h`](https://github.com/apple-oss-distributions/Security/blob/main/OSX/libsecurity_keychain/lib/SecTrustedApplicationPriv.h).
Availability can change with macOS releases.

Apply never reads password values, recreates items or adds trusted apps.
macOS may request approval per item. A list losing its last app stays
explicitly empty so future reads may require approval, including scheduled
jobs. The helper reads back each change and checks remaining app identities,
authorizations, labels, partition lists and prompt settings. A failure stops
the run. Earlier edits remain in place. Rerun the preview after any interruption.

Run `scripts/test-prune-macos-keychain-acls.sh` for in-memory and disposable
keychain tests. Add `--interactive` to test a real edit, a second preview and
a synthetic password read. Only the disposable keychain uses the password
`synthetic`.

## §3 macOS — Homebrew cask

- Published to the shared tap **`open-cli-collective/homebrew-tap`** as
  `Casks/<canonical_cask>.rb` (the manifest's `packages.homebrew.canonical_cask`;
  new CLIs set it to the binary short name, e.g. `slck` — grandfathered tools may
  differ).
- A **cask, not a formula** — we ship a prebuilt binary, not a source build. The
  cask also removes any quarantine metadata for the non-notarized binary (signed
  per §2A, but not notarized). The tap's `Formula/` directory is **deprecated**
  (cask-only since 2026-01-16); new
  CLIs MUST NOT add a formula, and the surviving `Formula/*.rb` are legacy
  remnants (§10).
- **Standard: goreleaser `homebrew_casks`.** goreleaser owns the canonical cask
  — URL/checksum wiring, `caveats`, and install hooks (slck's Gatekeeper
  `xattr -dr com.apple.quarantine` step is expressible as a cask hook). It is the
  single place release logic lives; see goreleaser's `homebrew_casks` docs.
- **Alias casks via a thin post-step.** `alternative_names` is goreleaser Pro
  only, so a tool with an alias (`slck`→`slack-chat-cli`, `jtk`→`jira-ticket-cli`)
  needs a post-step for the extra token/name. **Implementation (atomic form):**
  goreleaser *renders* the canonical cask but does **not** push it
  (`skip_upload: true`); a single post-step then commits the goreleaser-rendered
  canonical cask **plus** the alias copies to the tap in **one commit/push**. The
  alias copies take the canonical cask's URL/checksum verbatim (never recompute)
  and differ only in token/name. One atomic push means there is no window where
  the canonical cask is live but its alias isn't; the post-step MUST fail visibly
  on any push error — it MUST NOT set `continue-on-error: true` and MUST exit
  non-zero so the release job fails (a swallowed error here leaves the tap with
  no cask at all).
- The push to the tap uses the dedicated **`TAP_GITHUB_TOKEN`** (§6).
- **Current split (divergences, §10):** `google-readonly`, `salesforce-cli`,
  `hubspot-cli`, and both atlassian tools already use goreleaser `homebrew_casks`;
  `slack-chat-api` and `newrelic-cli` hand-roll the cask via heredoc in
  `release.yml`, and `newrelic-cli` additionally regenerates a
  `Formula/newrelic-cli.rb`. The reusable workflow standardizes on goreleaser
  casks + the alias post-step; the heredocs (and the nrq formula) are removed on
  migration.

---

## §4 Windows — winget and chocolatey

### §4.1 winget
Three-manifest YAML (version / installer / locale) submitted to
`microsoft/winget-pkgs` via `winget-publish.yml`; `test-winget.yml` validates
the manifests first. The version comes from the tag (`release.md`).

### §4.2 chocolatey
A `.nuspec` + install script published via `chocolatey-publish.yml`, validated
by `test-chocolatey.yml`. Chocolatey runs **automated moderation** on every
submission; the package MUST satisfy the `CPMR` rule series — principally
checksums on all downloaded artifacts, reachable/authoritative download URLs,
and complete package metadata. The exact rule set is encoded in the existing
`chocolatey-publish.yml`; when authoring the reusable workflow, lift the current
checks verbatim rather than re-deriving them.

---

## §5 Linux — apt/`.deb`, rpm, and Arch/pacman via `linux-packages`

This channel is **live and automated** — verified 2026-05-29: the shared repo
holds signed packages for `slck`, `jtk`, `cfl`, `sfdc`, and `google-readonly`
(gro's Linux package uses the long repo name, not the binary — a grandfathered
divergence, §10), plus `nrq` / `hspt` by config.

### §5.1 Package generation (nfpms)
goreleaser's `nfpms` block builds `.deb`, `.rpm`, and `.pkg.tar.zst`. Standard shape:

```yaml
nfpms:
  - package_name: <binary>
    vendor: Open CLI Collective
    maintainer: Open CLI Collective <https://github.com/open-cli-collective>
    description: <one line>
    license: MIT
    formats: [deb, rpm, archlinux]
    mtime: "{{ .CommitDate }}"
    bindir: /usr/bin
    contents:
      - src: LICENSE
        dst: /usr/share/licenses/<binary>/LICENSE
```

### Arch Linux / Omarchy

Omarchy uses Arch's pacman package manager. Publish native `.pkg.tar.zst`
packages through the existing `linux-packages` repository, with the same
`package-release` dispatch used for APT/RPM. Its receiver reads `.PKGINFO`,
places packages under `arch/x86_64` or `arch/aarch64`, signs each package and
repository database, and deploys the result through GitHub Pages.

Use `archlinux` in every Go CLI's nFPM formats. Preserve each manifest's Linux
package name, including the existing Google and Spotify names; executable names
remain unchanged. Users enroll the signing key and repository once using the
[repository instructions](https://github.com/open-cli-collective/linux-packages#arch-linux-pacman),
then install with `pacman -Syu <package>` and update with `pacman -Syu`.
The AUR is an optional discovery channel; it is not required for this binary
repository. Retune's Tauri pipeline packages the same validated Linux payload
with explicit Arch desktop dependencies before using the same receiver.

Use whole-second package timestamps (`mtime: "{{ .CommitDate }}"` in
GoReleaser) so tar entries and pacman MTREE integrity metadata agree. Validate
both architectures and exercise installation, file ownership/integrity,
uninstall, and reinstall in a clean Arch container. Packaging config changes
must be included in automatic-release path gates per [release.md §3](release.md#3-the-dual-gate-auto-release) so packaging-only fixes ship;
monorepos must include each tool’s config in both release and tool path scopes.

### §5.2 The dispatch contract
`release.yml` has a `linux-packages` job that hands the built packages off to
the shared repo via **`repository_dispatch`**:

- action: `peter-evans/repository-dispatch`
- repository: `open-cli-collective/linux-packages`
- event-type: **`package-release`**
- client-payload: `{ "package": "<binary>", "version": "${{ github.ref_name }}", "repo": "open-cli-collective/<repo>" }`
- token: **`LINUX_PACKAGES_DISPATCH_TOKEN`**
- **`continue-on-error: true`** — a publish hiccup MUST NOT fail the release.
  But the failure MUST still be surfaced, not swallowed (`release.md` §4.1).
  Surface it concretely — a follow-up step keyed on the dispatch step's outcome:

  ```yaml
  - if: steps.linux_dispatch.outcome == 'failure'
    run: echo '::warning::linux-packages dispatch failed — packages not refreshed' >> "$GITHUB_STEP_SUMMARY"
  ```

### §5.3 What `linux-packages` does on receipt
Its `receive-package.yml` downloads the `.deb`/`.rpm` from the source release,
**GPG-signs** them (`LINUX_PACKAGES_GPG_PRIVATE_KEY` / `…_PASSPHRASE`), rebuilds
APT metadata with **`reprepro`** and RPM metadata with **`createrepo_c`**,
commits, and deploys GitHub Pages. The public signing key lives at
`keys/gpg.asc`. End users add the apt/rpm repo URL + that key.

A new CLI's only obligation here is §5.1 (emit deb/rpm) + §5.2 (dispatch);
`linux-packages` is the shared sink and needs no per-CLI changes beyond being
listed in its README.

---

## §6 Secrets inventory

| Secret | Used for |
|---|---|
| `RELEASE_TAG_TOKEN` (or a GitHub App token) | the tag re-trigger (`release.md` §3.1) |
| `TAP_GITHUB_TOKEN` | push the cask to `homebrew-tap` (§3) |
| `CHOCOLATEY_API_KEY` | chocolatey publish (§4.2) |
| `WINGET_GITHUB_TOKEN` | winget-pkgs submission (§4.1) |
| `LINUX_PACKAGES_DISPATCH_TOKEN` | the §5.2 `repository_dispatch` |
| `MACOS_CERT_P12` | base64 of the code-signing cert+key `.p12` (§2A) |
| `MACOS_CERT_PASSWORD` | the `.p12` export password (§2A) |
| `MACOS_CERT_CN` | the cert Common Name = the `codesign --sign` identity (§2A) |
| `MACOS_CERT_LEAF_SHA` | the leaf SHA-1 the DR must pin, asserted by `check-signature` (§2A) |

The GPG signing keys (`LINUX_PACKAGES_GPG_*`) live in the `linux-packages` repo,
not in the CLI repos. `TAP_GITHUB_TOKEN` is intentionally scoped to Homebrew tap
publishing; auto-release tag pushes use `RELEASE_TAG_TOKEN` or a GitHub App
token and MUST NOT reuse the tap credential.

The four `MACOS_CERT_*` secrets (§2A) are **org-level** — one self-signed cert shared
by every keychain-backed tool. Each caller forwards them to the reusable workflow with
an **explicit four-line `secrets:` pass-through** (`macos-cert-p12|password|cn|leaf-sha`),
**never** `secrets: inherit`: the existing `secrets:` blocks remap names (e.g.
`TAP_GITHUB_TOKEN`→`homebrew-tap-token`), and `inherit` can't remap, so it would blank
those inputs and break the release. `_CN`/`_LEAF_SHA` aren't truly secret (both are
embedded in every signed binary) but are kept as secrets for uniform pass-through wiring.

---

## §7 Snap — decommissioned

Snap is **out of scope for the family and is being decommissioned.** It is not a
vestige — it is still wired up across the family in three states:

- **Active** `snap` jobs in `release.yml` (`snapcore/action-build` +
  `snapcore/action-publish`, reading `snap/snapcraft.yaml`): `slack-chat-api`,
  `hubspot-cli`, `newrelic-cli`.
- **Gated off**: `google-readonly` has the same job but `if: false`
  ("temporarily disabled — waiting for personal-files interface approval").
- **Orphaned** `snap/` dirs with no job: `salesforce-cli`, `atlassian-cli` `cfl`,
  `atlassian-cli` `jtk`.

(Snap is a `snap/snapcraft.yaml` file plus a workflow job — there is no goreleaser
`snapcrafts` block anywhere. "Active" means the job would publish on release; the
live Snapcraft-store listings were not independently confirmed.)

- **New CLIs MUST NOT add snap** — no `snap/` dir, no `snap` job, no Snapcraft
  listing.
- **Decommission steps:** for the active publishers (`slck`, `hspt`, `nrq`) and
  the gated-off `gro`: (1) remove the `snap` job from `release.yml`; (2) delete
  the `snap/` dir; (3) optionally unpublish or archive any Snapcraft-store
  listing. For the orphaned dirs (`sfdc`, `cfl`, `jtk`): delete the `snap/` dir.
- **User impact:** any existing snap users stop receiving updates — communicate
  the migration path (Homebrew/apt/rpm) before pulling a listing.

---

## §8 Artifact identity

Package identifiers are **user-facing and sticky** — a published winget/choco ID
is the string a user types to install, and changing it strands them. Two rules:

1. **New CLIs** derive identifiers from the **binary short name** (which is *not*
   the repo name — `slack-chat-api` ships `slck`).
2. **Every repo declares its identifiers in a machine-readable manifest**,
   `packaging/identity.yml` — the **authoritative** declaration. The model is
   *authoritative manifest + enforced duplicates*, with a clean split:
   - **Read-from-manifest** for everything the reusable workflows *generate*: the
     §5.2 dispatch `package`, the Homebrew alias list, the §2 keychain probe, the
     tag form. No duplication exists, so there is nothing to check.
   - **Enforced duplicate** for values that must also live in a tool-native file
     the tool owns (`.goreleaser` `name_template`/`package_name`/`homebrew_casks`,
     the winget manifests, the chocolatey `.nuspec`). The manifest stays
     authoritative; §8.2 `identity-check` enforces the native copies match it.

   The manifest is *not* a renderer for goreleaser/winget/choco config — those
   keep their tool-native files; the manifest is the authority those files are
   checked against.

### §8.1 The `packaging/identity.yml` schema (`open-cli-identity/v1`)

```yaml
schema: open-cli-identity/v1
repo: slack-chat-api
module: github.com/open-cli-collective/slack-chat-api
binary: slck
service_name: slack-chat-api            # keyring service / config dir
version_file: version.txt
goreleaser_config: .goreleaser.yaml

tag:
  prefix: v                             # 'cfl-v' for a monorepo tool
  version_scheme: major_minor_run_patch # version.txt = MAJOR.MINOR, patch = run number (release.md §2)

archives:
  name_template: "slck_v{{ .Version }}_{{ .Os }}_{{ .Arch }}"   # load-bearing — download URLs depend on it

packages:
  homebrew:
    canonical_cask: slck
    alias_casks: [slack-chat-cli]       # emitted by the thin alias post-step (§3)
    caveats: packaging/homebrew/caveats.txt
    postflight: packaging/homebrew/postflight.rb
  winget:     { id: OpenCLICollective.slack-chat-cli }   # grandfathered long form (§10)
  chocolatey: { id: slack-chat-cli }
  linux:      { package_name: slck }    # nfpm package_name AND the §5.2 dispatch 'package' key
  snap:       { state: decommissioning }                 # §7

keychain_probe:                         # drives the §2 darwin functional gate; one shared runner
  env_unset: [SLACK_CHAT_API_KEYRING_BACKEND]   # clear backend overrides so auto-detect runs
  seed_config:                          # written under the hermetic XDG_CONFIG_HOME
    path: slack-chat-api/config.yml
    content: |
      credential_ref: slack-chat-api/default
      workspace: smoke
  command: ["--profile", "default", "config", "show", "--json"]   # --profile is required; the seeded credential_ref becomes profile `default`
  output: json                          # json → assert jq paths; text → match regexes
  assertions:                           # output: json
    .backend: keychain
    .backend_source: auto
    .credential_ref: slack-chat-api/default
  # output: text alternative (e.g. atlassian) —
  #   output: text
  #   match: ['backend:\s*keychain', 'source:\s*auto']
```

**New CLIs** populate this from the binary short name (cask `slck`, winget
`OpenCLICollective.slck`, choco `slck`, linux `slck`, archive
`<binary>_v{{ .Version }}_…`). **Existing tools record their grandfathered
values** — `slack-chat-cli` (slck's winget/choco) matches neither repo nor
binary; `google-readonly` is gro's linux `package_name`; archive templates vary
(`hspt_{{ .Version }}`, `{{ .ProjectName }}_…`). The manifest captures reality
rather than forcing a user-facing ID change (§10).

### §8.2 The identity-check (single-source enforcement)

A manifest that nothing verifies is just one more drift source. The
**`identity-check`** composite action (`ci.md` §7, required on PRs) asserts the
**tool-native duplicates** (the "enforced duplicate" half of rule 2) match the
manifest: `.goreleaser` (`binary`, `archives.name_template`, nfpm
`package_name`, the `homebrew_casks` token), the winget manifests, and the
chocolatey `.nuspec`. The values the workflows generate directly from the
manifest (the §5.2 dispatch `package`, the alias-cask list, the keychain probe)
aren't duplicated, so there's nothing to check there. A mismatch fails the PR —
that's what makes the manifest authoritative rather than a fourth, silently
drifting copy.

### §8.3 Monorepo

One identity file **per binary** — `tools/cfl/packaging/identity.yml`,
`tools/jtk/packaging/identity.yml` (or a single file with a top-level `tools:`
map) — so each binary's release identity stays explicit. The alias cask
(`jira-ticket-cli` ← `jtk`) is just an `alias_casks` entry.

**Path resolution is asymmetric — tool-local identity, repo-root release config.**
The tool-local identity (the manifest, its `packaging/*` dirs, and `version_file`)
resolves relative to the tool root (`identity-check`'s `working-directory`, e.g.
`tools/cfl`). But `goreleaser_config` resolves relative to the **repo root**
(`identity-check`'s `repo-root` input, default `.`), because GoReleaser is a
repo-root release operation even in a monorepo — it needs `go.work`, shared
modules, root tags, and a root `dist/`, and the configs live at the root
(`.goreleaser-cfl.yml` with per-build `dir: tools/cfl`). The reusable `release.yml`
already runs GoReleaser from the repo root, so the same `goreleaser_config` value
serves both. A caller therefore passes `working-directory: tools/cfl` and leaves
`repo-root` at `.`. (For a flat repo both are `.`, so this is invisible.)

The nfpm `package_name` and the dispatch `package` key MUST match the manifest's
`packages.linux.package_name` — a mismatch routes packages under the wrong name
in `linux-packages`.

### §8.4 Several binaries from one release

A repo that ships more than one binary from **one module, one goreleaser config and
one tag stream** (`google-cli` ships `gro` and `grw` as `v1.2.N`) declares them in
a single manifest with `binaries:` instead of `binary:`. `repo`, `goreleaser_config`,
`version_file` and `tag` stay top-level; everything that is per-binary
(`archives`, `packages`, `keychain_probe`) moves under each entry:

```yaml
schema: open-cli-identity/v1
repo: google-cli
goreleaser_config: .goreleaser.yaml
version_file: version.txt
tag: { prefix: v, version_scheme: major_minor_run_patch }
binaries:
  - name: gro
    archives: { name_template: "gro_v{{ .Version }}_{{ .Os }}_{{ .Arch }}" }
    packages:
      homebrew: { canonical_cask: gro, alias_casks: [google-readonly] }
      winget: { id: OpenCLICollective.google-readonly }
      chocolatey: { id: google-readonly }
      linux: { package_name: google-readonly }
    keychain_probe: { ... }
  - name: grw
    archives: { name_template: "grw_v{{ .Version }}_{{ .Os }}_{{ .Arch }}" }
    packages: { ... }
```

A manifest declares exactly one of `binary:` or `binaries:`; `identity-check`
normalizes both to a `binaries` list for the workflows. The per-binary rules:

- Every goreleaser build sets `id:` and `binary:`. Each `archives[]`, `nfpms[]`
  and `homebrew_casks[]` entry must select **one** binary's builds/archives via
  `ids:`; an unfiltered entry (fine for a single binary) is a drift error here.
  Templates, package names and cask names are checked against the owning binary.
- Chocolatey packages nest per id: `packaging/chocolatey/<id>/<id>.nuspec` and
  `packaging/chocolatey/<id>/tools/`. winget manifests stay in `packaging/winget/`
  (they are id-named already).
- `release.yml` builds once, then runs each channel (homebrew, chocolatey, winget,
  linux-packages) as a matrix over the binaries that declare it, resolving each
  binary's Windows archives from `dist/artifacts.json`; the darwin gate and the
  code-signing identifier (`org.open-cli-collective.<name>`) run per binary.

This is distinct from §8.3: a monorepo of independently versioned tools keeps one
manifest per tool and prefixed tags; `binaries:` is for binaries that always ship
together under one version.

---

## §9 Consuming the reusable workflow

Canonical implementation:
`open-cli-collective/.github/.github/workflows/release.yml`. The local caller
passes the channels it ships and the goreleaser config path; the publish jobs
(homebrew / winget / chocolatey / linux-packages dispatch) are parameterized and
isolated per `release.md` §4.1. Pin the `@v1` ref. Secrets (§6) pass through
from the calling repo.

---

## §10 Current divergences

- **Snap**: active jobs in `slck`/`hspt`/`nrq`, gated off (`if: false`) in `gro`,
  orphaned `snap/` dirs in `sfdc` + atlassian `cfl`/`jtk`; decommission pending
  (§7).
- **Long-form winget/choco IDs** (`OpenCLICollective.slack-chat-cli`,
  `.newrelic-cli`, `.google-readonly`) predate the §8 binary-short-name
  convention — grandfathered, not migration targets.
- **Mixed archive templates**: `slck`/`nrq`/`gro` use `<binary>_v{{ .Version }}_…`
  (literal `v`); `hspt` uses `hspt_{{ .Version }}_…` (no `v`); `sfdc` +
  `atlassian-cli` use `{{ .ProjectName }}_{{ .Version }}_…` (no `v`). New CLIs
  standardize on the `_v` form (§8).
- **gro's Linux package name is `google-readonly`** (the repo/long name), not the
  binary `gro` — both the nfpm `package_name` and the §5.2 dispatch `package` key
  use `google-readonly`. Grandfathered; new CLIs use the binary short name (§8).
- **Homebrew `Formula/` remnants** in `homebrew-tap`: `newrelic-cli` (orphaned —
  formula stuck at 1.0.26 while the cask is 1.0.11), `gro` and `gmail-ro` (both
  marked deprecated 2026-01-28). Cask-only is the standard (§3); these should be
  removed and release automation kept from re-adding formulae.
- **Homebrew cask is split**: goreleaser `homebrew_casks` in `google-readonly`,
  `salesforce-cli`, `hubspot-cli`, `cfl`, `jtk`; hand-rolled heredoc in
  `slack-chat-api` and `newrelic-cli` (and `nrq` also regenerates a
  `Formula/newrelic-cli.rb`). Standard is goreleaser casks + a thin alias
  post-step (§3); the heredocs and the nrq formula are removed on migration.
- **`hubspot-cli`'s `linux-packages` dispatch lacks `continue-on-error: true`**
  (§5.2) — a dispatch failure would fail its release; add it on migration.
- **Overloaded token**: repos that still use `TAP_GITHUB_TOKEN` for tag pushes
  must split that path: `RELEASE_TAG_TOKEN` or a GitHub App token for the
  auto-release tag re-trigger, and `TAP_GITHUB_TOKEN` for Homebrew tap pushes
  (§6, `release.md` §3.1).
- **No reusable workflow yet** — `release.yml`, `chocolatey-publish.yml`,
  `winget-publish.yml`, and the per-channel test workflows are copy-pasted
  across repos (doubled per-tool in `atlassian-cli`).
- **CGO verification gate** is present in `slack-chat-api` and `newrelic-cli`;
  confirm it exists in every credstore-Keychain CLI's `release.yml` (§2).
