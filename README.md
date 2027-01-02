# agent-session-io
<!-- tackbox: chars=ascii -->

[![ci](https://github.com/nikitatsym/agent-session-io/actions/workflows/ci.yml/badge.svg)](https://github.com/nikitatsym/agent-session-io/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/nikitatsym/agent-session-io)](https://github.com/nikitatsym/agent-session-io/releases/latest)

Harness-neutral access to local coding-agent sessions.

`agent-session-io` is a Go library and a single `sessionio` CLI for
discovering, reading, exporting, and inspecting current sessions from
coding-agent harnesses. Codex, Claude Code, and OMP sources are supported.
Catalog-backed scan and search commands are in development against an
optional PostgreSQL 18 service.

The core reader stays usable without PostgreSQL, embeddings, a model
provider, or a background service.

## Install

macOS or Linux:

```sh
curl --proto '=https' --tlsv1.2 -fsSL \
  https://raw.githubusercontent.com/nikitatsym/agent-session-io/main/scripts/install.sh | sh
```

Windows PowerShell:

```powershell
irm https://raw.githubusercontent.com/nikitatsym/agent-session-io/main/scripts/install.ps1 | iex
```

With a Go toolchain:

```sh
go install github.com/nikitatsym/agent-session-io/cmd/sessionio@latest
```

The release installers select the current operating system and
architecture, download the latest GitHub Release archive, verify its
SHA-256 checksum, install into a user-owned directory, and connect shell
completion. Restart the shell after installation. Set `SESSIONIO_VERSION`
to install a specific tag, `SESSIONIO_INSTALL_DIR` to choose another
directory, `SESSIONIO_COMPLETION_SHELL` to override shell detection, or
`SESSIONIO_NO_COMPLETION=1` to skip completion setup.

Release archives are available for macOS, Linux, and Windows on amd64 and
arm64. GitHub build provenance can be verified with:

```sh
gh attestation verify sessionio_darwin_arm64.tar.gz \
  --repo nikitatsym/agent-session-io
```

### Nix

The public flake builds from source with locked nixpkgs and Go dependencies.
It exposes `packages.default`, `packages.sessionio`, `apps.default`, and
`apps.sessionio` for x86_64 and aarch64 Linux and aarch64 macOS. The locked
nixpkgs no longer supports x86_64 macOS; Nix does not target Windows.
Arbitrary source builds report `0-unstable-<revision>`, not a release tag;
`version --json` also reports the full commit and Nix package ownership.
For a source path without Git metadata, the version is `0-unstable-source`
and there is no commit.

```sh
nix run github:nikitatsym/agent-session-io -- version
nix build github:nikitatsym/agent-session-io#sessionio
nix profile add github:nikitatsym/agent-session-io
nix flake check github:nikitatsym/agent-session-io
```

To consume the package in a NixOS or Home Manager flake, add an input:

```nix
inputs.sessionio = {
  url = "github:nikitatsym/agent-session-io";
  inputs.nixpkgs.follows = "nixpkgs";
};
```

Pass `inputs` to modules through NixOS `specialArgs` or Home Manager
`extraSpecialArgs`, then use the package directly. NixOS:

```nix
{ inputs, pkgs, ... }: {
  environment.systemPackages = [
    inputs.sessionio.packages.${pkgs.stdenv.hostPlatform.system}.default
  ];
}
```

Home Manager:

```nix
{ inputs, pkgs, ... }: {
  home.packages = [
    inputs.sessionio.packages.${pkgs.stdenv.hostPlatform.system}.default
  ];
}
```

Following the consumer's nixpkgs is optional; it must provide a Go toolchain
new enough for `go.mod`. The package installs Bash, Zsh, and Fish completions
in standard Nix locations and supplies its runtime process-inspection tools.
Session reading needs no PostgreSQL service. Nix-managed binaries reject
`sessionio update` before network access or executable replacement. Update
with `nix profile upgrade` for profiles, or `nix flake update sessionio` and
rebuild the consuming NixOS/Home Manager configuration.


## CLI

Fang and Cobra provide styled help, shell completion, and manpage
generation:

```sh
sessionio --help
sessionio --version
sessionio version --json
sessionio completion zsh
sessionio completion install
sessionio update
sessionio sources
sessionio list --harness codex --time-field last_message_at --since 7d
sessionio list --current
sessionio list --current=exact --format json
sessionio list --sort created_at --order asc --time-style relative
sessionio show SESSION_ID
sessionio export SESSION_ID
```

`sessionio completion install` generates a static completion script and
connects it through a managed block in the detected shell profile. It is
safe to run repeatedly. PowerShell users can override the profile with
`--profile`.

`sessionio update` selects the latest release for the current platform,
verifies it against the published SHA-256 checksum file, and replaces the
current executable with rollback on failure. Public release redirects and
asset URLs are used directly, so checking for an update does not require a
GitHub API token or consume the GitHub REST API rate limit.

`sources` and `list` default to aligned human tables; on a terminal the last
column is cut to the terminal width, and piped output keeps every cell whole.
Cells holding control characters are printed quoted. Both accept
`--format human|json|ndjson`, and `--harness codex|claude|omp` can be
repeated. Tables print each digest-form ID as its shortest digest prefix of at
least 12 characters; the full ID is in JSON and NDJSON. A session ID prefix is
unique among the full and digest IDs of the listed harnesses' sessions, so
`show` and `export` accept it; after `list --harness`, a session of another
harness sharing the prefix makes `show` report the ambiguity. In `sources`,
`list`, and `show`, an info or warning code repeated across several sources,
sessions, or observations folds into one counted stderr line; errors are
listed one per item.

The `list` table shows `LAST MESSAGE` and `CREATED` in local time, or as ages
with `--time-style relative`; JSON and NDJSON carry `last_message_at` and
`created_at` as UTC RFC3339. `created_at` is an explicit
native conversation-beginning fact, or `null` when unknown. Codex uses
`session_meta.payload.timestamp` (the timestamp in direct metadata for direct
rollouts). Claude uses the last valid `cost-state.startTime` in epoch
milliseconds: its logical conversation beginning includes inherited history,
so a fork may inherit the original conversation's date. Missing facts have
no first-message, filename, or filesystem-time substitute.
OMP uses the explicit session-header `timestamp`, including a fork's new
native header date; last-message time uses numeric `message.timestamp`
milliseconds only for native `user` and `assistant` messages.
`last_message_at` is the maximum valid user or assistant message timestamp;
tool results, renames, model changes, and compaction do not advance it. Invalid
timestamps carry source-located diagnostics and remain in native records.
Codex also counts completed UserMessage/AgentMessage records using their
envelope timestamps, retaining mirrored response messages as distinct events.
Its cumulative thread-usage observations from token_usage_record and token_count
are non-additive. See the [Codex projection contract](docs/reader-contract.md#codex-rollout-projection)
for state facts, reasoning, and result-only completion tools.

`list --sort created_at|last_message_at --order asc|desc` defaults to
last-message descending, with unknown dates last in either direction and ties
ordered by harness and session ID. Inclusive `--since` and `--until` bounds
accept RFC3339 or elapsed durations such as `30m`, `7d`, or `2w` and require
`--time-field created_at|last_message_at`, independently of sorting. Unknown
dates do not satisfy a time predicate. Filtered and unfiltered listings expose
the same date facts. `list --current` reports sessions tied to live Codex or
Claude processes; `--current=exact` excludes probable evidence before matching
and regrouping. Runtime presence cannot be combined with `--since` or `--until`.

`list`, shell completion, session-selector resolution, and `scan` use an
advisory per-source cache. They can skip reopening a transcript if its size,
modification time, and file identity are unchanged. For OMP, the same must hold
for referenced blobs, artifacts, agent outputs, and tool outputs saved to
separate files. The reader reopens a transcript if its cache entry is missing
or stale. It ignores cache files with a different `sessionio` build ID.
If the reader cannot parse a cache file, it discards the entire file and
reports the problem on stderr. An unwritable cache does not prevent listing.
Runtime presence (`--current`) is never cached.

The cache directory is the platform user cache directory unless
`SESSIONIO_CACHE_DIR` or a `[cache]` section names another one:

```toml
[cache]
dir = "fixtures/cache"
enabled = true
```

`show` and `export` take the session ID printed by `list`; a unique
prefix of the ID or of its digest part is enough, and an ambiguous
prefix fails with the matching candidates. `show` provides
`--detail normalized|native|provenance`. `export` is the lossless
machine interface: it defaults to streaming, self-describing NDJSON and
accepts `--format json` for a single buffered document. Scripts and
agents should always pass their desired format explicitly.

OMP discovery spans every project bucket under `~/.omp/agent/sessions` and
nested subagent transcripts. A configured `agent_dir` names the data directory
containing `sessions` and `blobs`; otherwise native `PI_CODING_AGENT_DIR`,
`PI_CONFIG_DIR`, `PI_PROFILE`, and existing `XDG_DATA_HOME/omp` data routing
apply. Reading never calls OMP's mutating loader or repairs source files.
OMP runtime presence is explicitly `unavailable`; `--current` invents no match.

### Catalog and search

Catalog-backed commands need a configured PostgreSQL 18 endpoint and never
run implicitly. The server needs `pgvector` 0.8.5 or newer, `pg_textsearch`
1.3.1 or newer, and PostgreSQL's bundled `pg_trgm`. Newer extension versions
are accepted without an upper bound; exact build pins are not runtime
requirements. `pg_textsearch` must be in `shared_preload_libraries`, and all
three extensions must be enabled in the catalog database.

`postgres/compose.yaml` provides a tested local profile. To start it:

```sh
python3 dev.py pg-up
```

Create `~/.config/sessionio/config.toml` (or pass a file with `--config`):

```toml
schema = "sessionio.config/v1"

[search]
backend = "postgres"
dsn_env = "SESSIONIO_DATABASE_URL"
```

For the local Compose profile, set the endpoint and initialize the catalog:

```sh
export SESSIONIO_DATABASE_URL='postgresql://sessionio:sessionio-dev@127.0.0.1:5433/sessionio'
sessionio catalog init
sessionio doctor --scope postgres
```

For a local Unix socket with peer authentication, use `dsn` instead of
`dsn_env`, for example
`dsn = "postgresql:///sessionio?host=/run/postgresql&user=YOUR_USER"`.
The database role must own the catalog schema and have `CREATE` on the
database. An administrator can enable the extensions before initialization
so the sessionio role does not need superuser privileges.

```sh
sessionio --config config.toml catalog init
sessionio --config config.toml scan
sessionio --config config.toml search --mode lexical 'why did the protocol change'
sessionio --config config.toml search --mode literal 'ECONNRESET: socket hang up'
sessionio --config config.toml catalog state export --output state.ndjson
sessionio --config config.toml doctor --scope postgres
```

`[search]` is optional in the rest of the configuration: a file that declares
only `[sources]` or `[cache]` serves every reader command, and a catalog-backed
command under it fails with `postgres_not_configured` and exit `3`.

Configured source roots decide what a scan reads:

```toml
[sources.codex]
home = "fixtures/codex"

[sources.claude]
config_dir = "fixtures/claude"

[sources.omp]
agent_dir = "fixtures/omp"
```

A declared root wins over the harness environment variable (`CODEX_HOME`,
`CLAUDE_CONFIG_DIR`), which wins over the platform default. A relative root
resolves against the directory holding the configuration file, and every
command that reads sessions - `sources`, `list`, `show`, `export`, and `scan` -
uses the same resolution. Without a `[sources]` section discovery is unchanged.

`scan` reconciles every discovered session into a new candidate generation and
publishes it in one metadata transaction. A scan that fails before publication
leaves the previous generation active and unchanged, and reclaims the rows its
candidate had already written. One scan writes a catalog at a time: a scan
takes a writer lease for its whole lifecycle - write, publish, reclaim - and a
second scan fails with `scan_in_progress` and exit `3` instead of racing it.
Every scan starts by failing and reclaiming the candidate generations of
writers that no longer exist, so a catalog left dirty by a killed scan is
repaired by the next one.

Derived rows - sessions, events, evidence, relations, passages, projections,
and facets - live in shared immutable tables keyed by the session revision and
the builder versions that produced them. A generation is the set of derived
sessions it presents, recorded as membership rows; publishing moves a pointer
and copies nothing. Search takes that membership as a hard predicate before
every candidate limit, over one shared BM25 index and one shared trigram index.
Because the shared tables also hold superseded revisions until they are
reclaimed, index statistics cover more rows than any single generation
presents, so BM25 scores are comparable in order and sign, not in absolute
value.

A scan is incremental. Every source occurrence carries a checkpoint, and the
next scan classifies its container as `initial`, `unchanged`, `grown`,
`truncated`, `rewritten`, or `replaced`. An unchanged occurrence costs one
membership row: its transcript is never reopened and no derived row is written.
A session is rebuilt only when its revision has no retained rows for the
current builder versions. A source that disappeared keeps its retained evidence
and gains a tombstone. Structural relations are retained per session, and a
relation that points at another session or at another session's record is
resolved against the revisions the generation presents rather than by rereading
a peer transcript. A record-level target names the harness's own record
identifier, which the reader exposes as the observation's native key and the
catalog retains on every event row; a target that two retained records claim
stays unresolved and is counted.

Reclaim removes the membership of a superseded or failed generation and then
every derived row no live generation still references. A concurrent reader is
isolated by its own snapshot, so reclaim never removes a row a running search
depends on. A reclaim that deleted rows also takes them out of the BM25 corpus
statistics, so two generations that present the same rows score them
identically; this is why a scan that wrote rows persists them into their own
index segment before it publishes.

The scan record counts what the new generation presents. A refresh derives
those counts from what its parent presented plus the sessions the two do not
share, so its cost follows the sessions that changed rather than the corpus.
Relation resolution cannot be derived that way - whether a target reaches a
session depends on the whole presented set - so it is a full-build diagnostic:
`resolved_relations` and `unresolved_relations` are numbers when a generation
has no parent, are inherited when a refresh changed nothing, and are `null`
with `relations: N (resolution not computed)` otherwise.

Each scanned session retains a content-addressed compressed snapshot of its
native records, so two copies of one transcript share exactly one blob while
remaining two distinct observations. `--partial` publishes a generation even
when a source cannot be read; the failed source set travels with the generation,
the command exits `4`, and every result reports `catalog_complete:false`.

Acquired external observations are retained separately as compressed native
read-item snapshots linked by `external_snapshot_hash`; the canonical JSONL
snapshot and checkpoint remain byte-exact. External snapshots preserve binary
bytes, locators, revisions, limitations, and normalized evidence through source
deletion and catalog state export/import. Missing dependencies and payloads
above the record limit remain explicit limitations, never invented bytes. OMP
blob and artifact changes invalidate listing and catalog reuse even when the
transcript is unchanged.

`catalog state export|import` moves retained evidence - sources, occurrences,
snapshot blobs, immutable session revisions, and scan checkpoints - as one
versioned NDJSON stream. The stream starts with a
`sessionio.catalog.state-manifest/v1` record carrying the record counts and a
checksum over everything that follows. `import` validates the whole stream, its
checksum, every blob digest, and every reference before a single transaction,
requires an empty target, and commits all records or none. `export` refuses to
overwrite an existing file.

`search` answers only from a fresh, quiescent catalog. Before it reads, it
compares the sources it can list - through the advisory listing cache, opening
no transcript - with what the active generation presents, and checks that no
generation is left unreclaimed. A catalog that is already current costs that
comparison and nothing else. A catalog that is behind or dirty is scanned
first: the command reports `index is N sessions behind, scanning` or
`index holds unreclaimed rows of an interrupted scan, scanning` on stderr,
runs the scan, and answers from the generation it published. The machine
record states which happened in `catalog_refresh`. There is no serving from a
generation while it is being replaced: while another scan holds the writer
lease every search fails with `scan_in_progress` and exit `3`, and a scan the
gate had to run and that failed fails the search. A session belonging to a
source the active generation declares failed is not counted as behind, and a
catch-up the gate runs tolerates exactly the sources that generation declares
failed: it attempts each of them again, includes what it can now read, and
publishes the same failed set for what it still cannot. A generation published
with `--partial` therefore stays searchable and keeps reporting
`catalog_complete:false` until its sources recover. A source the active
generation does not declare failed still fails the scan, and with it the
search, so an automatic catch-up never widens a partial generation. A catalog
with no generation at all is not caught up automatically: initialization and
the first scan stay explicit.

`--mode lexical` uses the BM25 leg, `--mode literal` uses case-sensitive exact
containment, and every result
carries its session, passage, evidence locators, matched leg, catalog
generation, and completeness. Literal results report whether PostgreSQL used
the trigram index or the bounded scan. Projection text is byte-exact to the
native content except for U+0000, which no PostgreSQL text column can store;
a result whose text lost NUL bytes reports a `nul_removed` entry with the
removed-byte count in `projection_limitations`, and the evidence locator still
addresses the original bytes. Exit statuses are `0` for a match, `1` for a
valid search with no match, `2` for an invalid request, `3` for a missing
capability or a catalog that cannot answer yet, `4` for an explicitly requested
partial result, and `5` for a runtime or integrity failure.

Machine output and the Go reader API are current drafts until an explicit
contract-freeze decision. Before that decision, the project updates them in
place without compatibility shims.

The durable reader semantics are documented in the
[reader contract](docs/reader-contract.md).

## Development

The repository requires Go, Python 3, and `uv`. Unix runtime-presence tests
also require `ps` and `lsof` on PATH (`procps` provides `ps` on Linux).

```sh
python3 dev.py check
uvx pre-commit install
```

`dev.py` is the single development entry point:

- `python3 dev.py lint`
- `python3 dev.py test`
- `python3 dev.py e2e`
- `python3 dev.py check`

Lint includes project-owned Go checks and
`uvx tackbox@latest lint .`. Pre-commit and CI run the same complete
`dev.py check`. CI additionally runs `nix flake check`; after any `go.mod` or
`go.sum` change, refresh `vendorHash` in `nix/package.nix` from the hash the
failing build reports.

The PowerShell completion test runs by default on Windows. To run it on Linux
or macOS, put `pwsh` on PATH and run `go test -tags pwsh ./internal/completion`.

Platform-specific runtime-presence helpers and tests use OS-specific build
constraints. The CI `windows` job compiles and runs Windows tests with
`go test ./...`. On Linux or macOS, `dev.py check` does not compile or run
Windows test files; its `release-build` step cross-compiles Windows production
code only.

PostgreSQL-backed tests use `SESSIONIO_TEST_DATABASE_URL` when it names a
PostgreSQL 18 endpoint with the [required extensions](#catalog-and-search).
This avoids starting the Compose profile for endpoint-backed tests. If the
variable is unset or empty, a non-empty `CI` enables automatic Compose
startup; otherwise those tests fail with a setup hint. To use the profile
locally, run `python3 dev.py pg-up` and set `SESSIONIO_TEST_DATABASE_URL` to
the endpoint it prints. `SESSIONIO_TEST_ADMIN_DATABASE_URL` names the endpoint
the privilege tests use to create and drop a temporary limited role; it
defaults to the primary endpoint, which must then permit those operations.

The full `dev.py check` and `dev.py acceptance` still require Docker even
with an explicit test endpoint: their `pg-adversarial` cases build the
profile image as needed and boot deliberately broken servers.

## Release

Pushing a semantic version tag runs the complete check, builds
cross-platform archives with GoReleaser, publishes checksums, and records
GitHub build provenance:

```sh
git tag v0.1.0
git push origin v0.1.0
```

## License

Mozilla Public License 2.0. See [LICENSE](LICENSE).
