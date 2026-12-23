# meta-ads-cli

A command line interface to the Meta Marketing API, generated from Meta's own SDK.

309 resources, 1445 operations, every parameter typed and every enum resolved — because
the commands are not written by hand. `tools/gen_command_tree.py` walks the AST of
[facebook-python-business-sdk](https://github.com/facebook/facebook-python-business-sdk),
which Meta generates from its internal API specs, and emits a schema the Go binary embeds.
When Meta ships a new API version, you regenerate rather than catch up.

Built to be scripted against and called by language models: JSON by default, structured
discovery commands, real exit codes, and a `--dry-run` that shows the request without
sending it.

## Install

```bash
brew install --cask KudcraftsHQ/tap/meta-ads-cli
```

Or without Homebrew:

```bash
curl -fsSL https://raw.githubusercontent.com/KudcraftsHQ/meta-ads-cli/main/scripts/install.sh | bash
```

Or grab a tarball from [releases](https://github.com/KudcraftsHQ/meta-ads-cli/releases),
or build it yourself:

```bash
go install github.com/KudcraftsHQ/meta-ads-cli/cmd/meta-ads@latest
```

The Homebrew install brings shell completions with it. Installing any other way, see
[Shell completion](#shell-completion) below.

## Authenticate

The minimum is an access token:

```bash
export META_ACCESS_TOKEN="EAAB..."
export META_ACCOUNT_ID="act_123456"     # optional, becomes the default --id
export META_APP_SECRET="..."            # optional, enables appsecret_proof
export META_API_VERSION="v26.0"         # optional, defaults to the generated version
```

For more than one account, use profiles in `~/.config/meta-ads/config.toml`:

```toml
access_token = "EAAB..."
account_id = "act_111"

[client-b]                  # same token, another account
label = "Client B"          # optional, shown by `config show` and `config profiles`
account_id = "act_222"

[client-c]                  # its own token, from another app
access_token = "EAAC..."
app_secret = ""             # don't inherit the default profile's secret
account_id = "act_333"
```

A profile inherits `access_token`, `app_secret` and `api_version` from the default profile
(the keys at the top, or under `[default]`) when it leaves them out. `account_id` is never
inherited.

```bash
meta-ads insights -a client-b --level campaign    # by profile name, credentials included
meta-ads insights -a act_222 --level campaign     # by id, with the current credentials
meta-ads insights --profile client-b --level campaign
```

Explicit flags beat environment variables, which beat the named profile, then the default
profile, then the built-in default. Check what resolved, that it works, and which accounts
the token can see:

```bash
meta-ads config show
meta-ads config verify
meta-ads config accounts -o table
```

## Find your way around

The API is too large to learn from `--help`, so discovery is a first-class command.

```bash
meta-ads list                              # every resource
meta-ads list ad-account                   # its 115 operations
meta-ads describe campaign update          # parameters, types, accepted values
meta-ads describe ad-account --fields      # what --fields accepts
meta-ads tree -o json                      # the whole catalog, for a program to read
```

`describe` prints the accepted values for constrained parameters, which is usually the
question you actually have:

```
$ meta-ads describe ad-account create-campaign
POST {id}/campaigns
  meta-ads ad-account create-campaign --id <AdAccount id> [flags]

FLAG                     TYPE                                 VALUES
--objective              objective_enum                       APP_INSTALLS BRAND_AWARENESS ... OUTCOME_SALES
--special-ad-categories  list<special_ad_categories_enum>     CREDIT EMPLOYMENT HOUSING ... NONE
--daily-budget           unsigned int
```

## Use it

```bash
# How much of the ad account's rate-limit budget is left (run before a bulk job)
meta-ads usage -o table

# Read an account
meta-ads ad-account get --fields id,name,account_status,currency

# Create a campaign
meta-ads ad-account create-campaign \
  --name "Launch" \
  --objective OUTCOME_SALES \
  --status PAUSED \
  --special-ad-categories '[]' \
  --daily-budget 500000

# Every ad in the account, as one JSON document
meta-ads ad-account get-ads --all --max-items 5000 --fields id,name,status

# ...or streamed a line at a time, which starts printing immediately
meta-ads ad-account get-ads --all -o ndjson | jq -r '.id'

# Anything the generated tree does not cover
meta-ads raw GET act_123/ads --params '{"fields":"id,name","limit":5}'
```

### Reporting

Insights is most of what anyone does with this API, so it gets a hand-written command
with the defaults filled in — a standard metric set, identity columns for the level you
asked for, and `last_30d` when you give no dates:

```bash
meta-ads insights --level campaign --preset last_7d -o table
meta-ads insights --level ad --since 2026-07-01 --until 2026-07-31 --all -o csv > july.csv
meta-ads insights --level adset --breakdowns publisher_platform,age
```

Several ad accounts can be read at once:

```bash
meta-ads insights --all-accounts --preset yesterday -o table
meta-ads insights -a client-b,act_333 --level campaign --all
meta-ads ad-account get-campaigns --all-accounts --fields id,name,status --all
```

`--all-accounts` covers every account named in the config file or, when fewer than two are,
every account the token can see. Rows are merged into one `data` array (streamed with
`-o ndjson`) and each carries its `account_id`. If one account fails the command fails, so a
merged report is never silently partial. Only `insights` and the GET operations of
`ad-account` accept this: everything else, writes above all, takes exactly one account and
exits `2` otherwise.

The full edge is still there as `meta-ads ad-account get-insights` if you need a parameter
the shortcut does not expose.

### Media

```bash
meta-ads image upload ./creative.png
meta-ads video upload ./ad.mp4 --wait          # chunked, then waits for encoding
meta-ads video upload s3://assets/ad.mp4 --wait
```

File arguments accept a path, `@path`, `file://`, `https://` or `s3://bucket/key`. S3 uses
the default AWS credential chain.

For a large video, handing Meta a URL beats streaming the bytes through your machine:

```bash
url=$(meta-ads s3 presign s3://assets/ad.mp4)
meta-ads ad-account create-ad-video --file-url "$url"
```

## Flags worth knowing

| Flag | |
|---|---|
| `--dry-run` | Print the request that would be sent, credentials redacted. Nothing goes out. |
| `-o, --output` | `json` (default), `ndjson`, `table`, `csv` |
| `--pretty` | Indent JSON |
| `--all`, `--max-items` | Follow pagination on list responses |
| `--params` | A JSON object merged into the request; explicit flags win |
| `--fields` | Comma-separated field selection (`--select` is an alias) |
| `-v, --verbose` | Log requests and Meta's rate-limit headers to stderr |
| `--max-retries` | How many times to retry a transient failure: 5xx, timeouts, resets (default 3) |
| `--max-wait` | Longest throttle the CLI sleeps through, once (default `60s`; `0` never waits) |
| `--cache-ttl` | How long GET responses are reused from the disk cache (default `60s`) |
| `--no-cache` | Always call Meta; skip the GET cache |
| `--profile` | Which config-file profile to use |
| `-a, --account` | Ad account to act on: an id or a profile name; reads take a comma-separated list (`--account-id` is an alias) |
| `--all-accounts` | Read every configured account (`insights`, `ad-account` GETs) |

Exit codes, so scripts can branch:

| | |
|---|---|
| `0` | success |
| `1` | generic failure |
| `2` | bad parameters |
| `3` | authentication or permission |
| `4` | rate limited |
| `5` | server-side or transient |
| `6` | not found |

### Rate limits

Every caller on an ad account (the apps, the sync jobs, every agent running this CLI) draws on
one per-account budget, and insights calls weigh the most. On Meta's lowest access tier a
throttle lasts tens of minutes, and **every call made while throttled extends it for
everyone**. So the CLI is built to spend fewer calls and to stop when told to:

- **Check before a bulk job.** `meta-ads usage` makes one cheap call (`GET act_<id>?fields=id`,
  never cached) and prints the parsed `X-Business-Use-Case-Usage`, `X-Ad-Account-Usage` and
  `X-App-Usage` headers plus the access tier, as JSON or `-o table`.
- **A warning at 75%.** When any usage metric on any response reaches 75%, one line goes to
  stderr, with or without `--verbose`.
- **Throttles are not retried blindly.** On codes 4, 17, 32, 613, 80000–80014 or HTTP 429 the
  CLI reads `estimated_time_to_regain_access` (and `Retry-After`). If that fits `--max-wait`
  it sleeps exactly that long, once, and tries again. Longer, or not reported: it fails at once
  with exit code `4` and a message like

  ```
  meta-ads: Meta throttled ad account act_123 — regain in ~23 min (tier: development_access)
  ```

  Transport errors and 5xx still retry on exponential backoff (`--max-retries`).
- **Repeated reads are cached.** Successful GETs, insights pages included, are kept under
  `$XDG_CACHE_HOME/meta-ads` for `--cache-ttl` (60 s). Entries sit in a directory per token
  hash so profiles never mix, the token is never written to disk, and any write (POST/DELETE)
  clears the cache for that token, so you never read back a status you just changed.

## Shell completion

```bash
meta-ads completion zsh > "${fpath[1]}/_meta-ads"
meta-ads completion bash > /etc/bash_completion.d/meta-ads
```

Completion knows the enum values for every constrained parameter and the selectable fields
for every resource, both straight out of the generated tree.

## Regenerating the command tree

The generated schemas are committed, so building and contributing needs only Go. Python is
needed only to regenerate, which is when Meta ships a new API version:

```bash
make tree      # downloads the SDK, regenerates internal/tree/schemas
make test
```

CI regenerates on every run and warns when the committed tree has drifted from the SDK.

## How it is put together

```
tools/gen_command_tree.py   walks the Facebook SDK's AST -> schemas
internal/tree/schemas/      meta.json (130 B) + index.json (200 KB) + 309 resource files
internal/tree/              embeds them; resolves one resource per invocation
internal/graph/             HTTP, appsecret_proof, retries, throttles, usage, GET cache,
                            pagination, error mapping
internal/dispatch/          schema -> cobra commands, flag coercion, the CLI surface
internal/upload/ store/     media uploads and S3
```

Two things are worth knowing about the design.

**The tree is never fully loaded.** Registering 1445 commands would mean parsing 2 MB of
JSON on every invocation, including `--help`. Instead the arguments are inspected, the named
resource is looked up in the embedded filesystem, and only that one file is unmarshalled.

**The generator stays in Python.** It parses Python source, and Python's `ast` module is the
right tool for that. It is a build-time script that never ships in the binary.

## Prior art

The idea, and the approach of generating the command surface from Meta's Python SDK, comes
from [radjathaher/meta-ads-cli](https://github.com/radjathaher/meta-ads-cli), written in Rust.
This is an independent implementation in Go, not a port: the tree is regenerated from the
upstream SDK rather than copied, and the schema, the lazy-loading design, the retry and
pagination behaviour, the output formats, profiles and the insights command are new here.

## License

MIT. The generated command tree is derived from
[facebook-python-business-sdk](https://github.com/facebook/facebook-python-business-sdk),
which carries Meta's own license; what is extracted from it — endpoint names, HTTP methods
and parameter types — is a factual description of a public API.
