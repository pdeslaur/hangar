# hangar

Go services, each built into an image with [ko](https://ko.build) and published
to `ghcr.io/pdeslaur/<service>`.

| Service | |
|---|---|
| [alert-relay](cmd/alert-relay) | Sends a rule engine's alerts to a Matrix room through matrix-relay, once as they fire and once as they resolve. |
| [cloudflared-svid](cmd/cloudflared-svid) | Runs a Cloudflare tunnel with credentials cloudflare-sts hands its SPIFFE identity. |
| [ha-config-sync](cmd/ha-config-sync) | Keeps Home Assistant's automations, scripts and scenes in a GitHub repository, deploying its commits and syncing the UI's edits back. |
| [matrix-relay](cmd/matrix-relay) | Keeps an end-to-end encrypted Matrix session for an app that can't. |
| [jellyfin-sso](cmd/jellyfin-sso) | Puts Jellyfin behind single sign-on, apps included, with tokens of its own. |
| [keybroker](cmd/keybroker) | Derives each workload's secrets from one master secret and its SPIFFE ID. |
| [oidc-relay](cmd/oidc-relay) | Authenticates an app's OIDC client with its SPIFFE identity instead of a secret. |
| [seerr-sso](cmd/seerr-sso) | Puts Seerr behind single sign-on, through jellyfin-sso and Seerr's Jellyfin Quick Connect. |
| [smtp-relay](cmd/smtp-relay) | Sends an app's SMTP email through cloudflare-sts, with its SPIFFE identity. |
| [spiffe-oidc-publisher](cmd/spiffe-oidc-publisher) | Publishes a SPIFFE trust domain's JWT keys as static OIDC discovery documents in a bucket. |
| [spire-entries](cmd/spire-entries) | Makes a SPIRE server's registration entries match a JSON file. |
| [spliitforynab](cmd/spliitforynab) | Imports Spliit Cloud group expenses into YNAB. |
| [tuwunel-svid-sts](cmd/tuwunel-svid-sts) | Exchanges SPIFFE JWT-SVIDs for Matrix access tokens. |

Each service's README covers how to configure and run it.

## Images

Each service's image is published to `ghcr.io/pdeslaur/<service>`, tagged
`latest`, for `linux/amd64` and `linux/arm64`. Images are built on
[`cgr.dev/chainguard/static`](https://images.chainguard.dev/directory/image/static/overview),
except cloudflared-svid's, which is built on Cloudflare's
[`cloudflare/cloudflared`](https://hub.docker.com/r/cloudflare/cloudflared).
They're rebuilt daily to pick up base image fixes.

The [build workflow](.github/workflows/build.yaml) signs them with
[cosign](https://github.com/sigstore/cosign) keyless signing. Verify one with:

```sh
cosign verify ghcr.io/pdeslaur/<service>:latest \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com \
    --certificate-identity https://github.com/pdeslaur/hangar/.github/workflows/build.yaml@refs/heads/main
```

## Contributing

[AGENTS.md](AGENTS.md) covers the repository's layout, the checks a pull request
must pass and how to run them, and how the images are built.
