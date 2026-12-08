# ha-config-sync

Keeps [Home Assistant](https://www.home-assistant.io)'s automations, scripts, scenes, packages, YAML dashboards and themes in a GitHub repository, while its UI keeps editing its own. It runs beside Home Assistant, in its pod, sharing its configuration directory: it deploys the repository's commits whose [Chainguard Checks](https://www.chainguard.dev) passed, and carries the UI's edits back as pull requests, which it merges once their Checks pass.

It authenticates to GitHub with the pod's [SPIFFE](https://spiffe.io) identity, through [octo-sts](https://github.com/octo-sts/app), and to Home Assistant with nothing: `config_sync`, a small integration it installs, answers it on a Unix socket in the configuration directory.

## Who owns what

| Paths | Owner |
|---|---|
| `automations/`, `scripts/`, `scenes/`, `packages/`, `dashboards/`, `themes/` | The repository. Home Assistant shows them read-only. |
| `automations.yaml`, `scripts.yaml`, `scenes.yaml` | Both. The UI's editors write only these; its edits go to the repository, and the repository's come back, unless the UI edited the same file since. |
| `configuration.yaml`, `.storage/` and the rest | Neither: never deployed, never synced. |

Nothing merges: when the UI and the repository both edit a UI file, the UI's edits win, and the repository's are redone. A deploy writing a UI file only matches what Home Assistant already has once its sync merges, so nothing loops. A UI save landing between the comparison and the rename is lost, a window of milliseconds.

`configuration.yaml` loads both, with labeled keys, and enables the integration:

```yaml
homeassistant:
  packages: !include_dir_named packages/

automation ui: !include automations.yaml
automation code: !include_dir_merge_list automations/
script ui: !include scripts.yaml
script code: !include_dir_merge_named scripts/
scene ui: !include scenes.yaml
scene code: !include_dir_merge_list scenes/

frontend:
  themes: !include_dir_merge_named themes/

# Each YAML dashboard, by its URL, which needs a hyphen. Adding one takes a
# restart; editing one doesn't.
lovelace:
  dashboards:
    dashboard-home:
      mode: yaml
      filename: dashboards/home.yaml
      title: Home

config_sync:
```

## How it works

- **The integration.** As it starts, before Home Assistant, it writes `config_sync` into `custom_components/` and tells systemd it's ready. Home Assistant loads an integration's code only as it starts, so a new version takes a restart. The integration serves HTTP on `.config_sync/api.sock`: `POST /check` runs Home Assistant's configuration check, `POST /reload` the reload services of `automation`, `script`, `scene`, a package's domains, `frontend.reload_themes`, or `homeassistant.reload_all`, `POST /failed` and `POST /succeeded` raise or dismiss a persistent notification and fire `config_sync_failed` or `config_sync_succeeded`, with `kind` (`deploy` or `sync`), `sha` and `message`, for automations to forward.
- **Deploying.** Every `POLL_INTERVAL`, it asks for `BRANCH`'s head, conditional on the last one it saw, which costs no rate limit while the branch hasn't moved. A new commit waits for its `Chainguard Checks` check runs: when they fail, or none pass within `CHECKS_TIMEOUT`, it skips the commit. A pull request's merge commit doesn't wait when it holds the same tree as the pull request's head and the head's Checks passed: the same files were already checked. Once they pass, it extracts the commit's owned directories and UI files, regular files only. It takes a UI file only when Home Assistant's copy is still the last applied commit's, by its git hash, so only the repository changed it; when Home Assistant's copy is neither that one nor the commit's, the UI has edits the repository doesn't have yet, and it skips the commit and reports it, and the UI's next sync supersedes the repository's edits. It swaps what changed into place with renames, and has Home Assistant check the configuration. A refused configuration is rolled back, reported, and the commit skipped; an accepted one is reloaded, `homeassistant.reload_all` when `packages/` changed, since a package can hold any integration, `frontend.reload_themes` for `themes/`, and nothing for `dashboards/`, which Home Assistant reads again once a file is newer than its copy. It remembers the commits it applied and skipped in `.config_sync/state.json`.
- **Reporting deploys.** Each commit it deploys or skips gets a `Home Assistant deploy` check run, beside the notification: success when deployed, or when nothing Home Assistant loads changed; skipped when its Checks failed or never passed; failure when Home Assistant refused it, the UI's edits conflict with it, or the reload failed. A run it can't create is logged, not retried. It isn't a `Chainguard Checks` run, so it doesn't count toward a commit's Checks. Only the commits it looks at get one: a commit pushed and passed over before its Checks finish has none.
- **Syncing.** It watches the configuration directory for the UI's files, and `DEBOUNCE` after the last write, or as it starts, compares them with `BRANCH`'s by their git hashes. When they differ, it commits them on `BRANCH` through the Git Data API, moves `SYNC_BRANCH` to that commit by force, and opens a pull request if none is open. Once the commit's Checks pass, it squash-merges it, naming the commit it checked, so a newer one is never merged unchecked. When they fail, it leaves the pull request open, to show why, and reports it. When the UI's files match `BRANCH` again, it closes the pull request.
- **Without branch protection.** It works on private repositories of GitHub's free plan, which have no rulesets or auto-merge: it waits for the Checks itself, both before merging and before deploying, whoever pushed.

## Trust

- **GitHub.** It fetches a JWT-SVID for `OCTO_STS_AUDIENCE` from the Workload API and exchanges it at octo-sts, with the [Chainguard SDK](https://github.com/chainguard-dev/sdk), for a token of the repository's trust policy, `.github/chainguard/<IDENTITY>.sts.yaml`, which it reuses for 50 minutes of its hour. The policy needs `contents: write` and `pull_requests: write` to sync, and `checks: write` to read Checks and report deploys:

  ```yaml
  issuer: https://oidc.example.org
  subject: spiffe://example.org/svc/homeassistant
  permissions:
      contents: write
      pull_requests: write
      checks: write
  ```

  octo-sts must reach the issuer's discovery document. Whoever holds the pod's identity can push to the repository, as the pod already controls Home Assistant.
- **Home Assistant.** The socket, `0600` in a `0700` directory, is reachable by the containers sharing the configuration directory as the same user, Home Assistant's and this one. It takes no token: a long-lived access token would be an administrator's credential that never expires.

## Configuration

| Variable | Default | |
|---|---|---|
| `REPOSITORY` | | The configuration's repository, `owner/name`. Required. |
| `CONFIG_DIR` | `/config` | Home Assistant's configuration directory. |
| `BRANCH` | `main` | The branch it deploys, and merges the UI's edits into. |
| `SYNC_BRANCH` | `ha-ui-sync` | The branch carrying the UI's edits, moved by force. |
| `IDENTITY` | `ha-config-sync` | The repository's octo-sts trust policy. |
| `OCTO_STS_URL` | `https://octo-sts.dev` | octo-sts. |
| `OCTO_STS_AUDIENCE` | `octo-sts.dev` | The JWT-SVIDs' audience. |
| `POLL_INTERVAL` | `30s` | How often it looks for new commits and Checks. |
| `DEBOUNCE` | `30s` | How long the UI's files stay unwritten before it syncs. |
| `CHECKS_TIMEOUT` | `30m` | How long it waits for a commit's Checks. |
| `SPIFFE_ENDPOINT_SOCKET` | | The Workload API, like `unix:///run/spire/agent/api.sock`. |

Run it as Home Assistant's user, so that the files it deploys are Home Assistant's.

## Testing

`internal/haconfig`'s tests run against a fake GitHub and a fake integration. The integration's own test runs it in a real Home Assistant, with docker, when `HOMEASSISTANT_IMAGE` names one:

```sh
HOMEASSISTANT_IMAGE=ghcr.io/home-assistant/home-assistant:stable go test ./internal/haconfig/...
```

## Image

`ghcr.io/pdeslaur/ha-config-sync`, for `linux/amd64` and `linux/arm64`, tagged `latest` and with the short commit SHA. See [Images](../../README.md#images) for how it's built and how to verify its signature.
