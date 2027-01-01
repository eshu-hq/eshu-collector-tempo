# Operating the Tempo collector

Most of the time you'll interact with this collector through the host, not directly. Still, it's worth knowing how it installs, what its results are telling you, and where to poke when a target goes quiet.

## How it runs

The extension host uses its `process` runner: one `collector-sdk/v1alpha1` Request in on stdin, one Result out on stdout. No arguments (or `--sdk-stdio`) serves one claim, and that's the only serving mode. If you're looking for flags, ports, or a health endpoint, there aren't any.

```bash
go run ./cmd/collector --sdk-stdio < request.example.json
```

The committed [request.example.json](../../request.example.json) targets a local Tempo at `http://127.0.0.1:3200` with no token. With no local Tempo running, the result reports the connection failure and the command still exits cleanly.

## Image and seed

Releases publish `ghcr.io/eshu-hq/eshu-collector-tempo`, a single static binary at `/usr/local/bin/collector` on a distroless base with no shell, running as user `65532:65532`. The binary doubles as its own installer. Your init container runs something like:

```bash
collector seed --dest DIR [--image-ref ghcr.io/eshu-hq/eshu-collector-tempo@sha256:DIGEST]
```

Seed writes `DIR/collector` (mode 0755) and `DIR/manifest.yaml` (mode 0644), replacing files atomically, and prints two confirmation lines to stdout:

```text
seeded collector sha256:<digest> changed=<bool>
seeded manifest.yaml sha256:<digest> changed=<bool>
```

Re-run it whenever you like. It's built for that.

Pass `--image-ref`, or set `COLLECTOR_IMAGE_REF` and let the flag win when both exist, and seed stamps the deployed digest into the seeded manifest. An image can't know its own digest, so the deployer supplies it. One trailing newline gets trimmed, because copy-paste happens. Any other shape exits non-zero before a single file is written, and the bad value never gets echoed back. Skip the ref and the committed `manifest.yaml` digest (either the pre-tag placeholder or the post-tag pinned release digest) ships unchanged. Tests check that the manifest names a full lowercase sha256 digest; pin the published release digest in a follow-up PR after tagging or stamp the deployed digest with `collector seed --image-ref`.

Identity for your notes: `dev.eshu.collector.tempo`, version `0.2.1`, collector kind `tempo`, platform `linux/amd64`, compatible core `>=0.1.1 <0.2.0`.

## Deadlines

One claim, one hard deadline. The host kills the process at the initial lease expiry, and the collector stops starting provider calls `min(2s, 5% of remaining time)` before that line. A claim that shows up already out of time fails retryable as `claim_deadline_exceeded` with zero provider contact. If you see that class often, either the lease is tight or the target is slow, and the lease is the easier fix.

## Reading the signals

Provider outcomes map to results like this. Keep the list near your dashboards:

- `401` or `403` from Tempo becomes a `permission_hidden` warning, and the result degrades to partial. You still get what the credential could see.
- `404`, `405`, or `501` (and `400` on TraceQL metrics endpoints) becomes an `unsupported` warning, and the result degrades to partial. That usually means the endpoint, metrics-generator feature, or API version differs from what this collector expects.
- `429` is retried up to two times on Tempo metadata and service-graph endpoints; if still rate-limited, it becomes a `rate_limited` warning and the result degrades to partial so whatever else succeeded is preserved. Unhandled provider `429` failures map to retryable `rate_limited`.
- Other provider or transport trouble lands as terminal or retryable per the bounded failure class in the result.
- A bad activation fails terminal as `invalid_config` before provider contact.
- An oversized result fails terminal as `result_too_large` against `limits.maxResultBytes`.

Each claim writes one `collector.claim_completed` record per claim (plus a bounded warning record if telemetry collection or the stdout write fails) as canonical `telemetrycontract.NewLogger` JSON on `stderr` for both successful and failed claims, including W3C `trace_id` and `span_id` correlation when trace context is present. It carries claim identity, bounded counts, and failure vocabulary only — never a token, tenant ID, target URL, TraceQL query, or provider response body. `stdout` stays strictly reserved for the single `collector.Result` JSON payload.

Metrics and traces run through `github.com/eshu-hq/eshu-sdk/otel` (`BootstrapCollector`): live `eshu_dp_tempo_*` counters and histograms are recorded in-process and relayed to the host in `Result.Telemetry`, and bounded `collector.claimed_run`, `tempo.observe`, and `tempo.fetch` spans flush over OTLP when `OTEL_EXPORTER_OTLP_ENDPOINT` is configured (bounded non-fatal shutdown). See the [Telemetry reference](../reference/telemetry.md) for the full metric, span, log, and environment-variable contract.

## Transport security (HTTPS rollout)

`targets[].base_url` requires `https://` for all non-loopback hosts. Cleartext `http://` is permitted only for loopback hosts (`localhost`, `127.0.0.0/8`, `::1`), such as local development or a loopback TLS-terminating sidecar proxy. Before upgrading an existing deployment whose activation points at a non-loopback `http://` endpoint, switch `base_url` to `https://` (or route through a loopback sidecar proxy) so client construction does not fail closed.

## Troubleshooting, in the order we'd try it

Start with config. `invalid_config` almost always means a stray key or a casing slip in `limits`, so compare against the example. Remember that unknown fields fail closed on purpose.

Next, check credentials. The collector sends at most two headers: `Authorization: Bearer <token>` from `token_env`, and `X-Scope-OrgID: <tenant>` from `tenant_id` or `tenant_id_env` (see [Configuration](../reference/configuration.md)). A named-but-unset `token_env` or `tenant_id_env` fails at parse time, while `permission_hidden` warnings mean the credential resolved but the provider answered `401` or `403`. On Grafana Cloud, check that the Access Policy token carries the `traces:read` scope and that the tenant matches the stack. That scope is the minimum, but the direct Grafana Cloud Tempo endpoints (`tempo-prod-*.grafana.net`) expect HTTP Basic Auth (`<instance_id>:<token>`), not a bare bearer token, so this bearer-only collector cannot talk to them directly and sending `Authorization: Bearer` straight through returns `401` (surfaced as `permission_hidden`). Put an auth-terminating gateway or proxy that accepts bearer tokens in front of the collector for Grafana Cloud targets. Those are different problems with different fixes.

If results come back partial with `unsupported` warnings, confirm the target really serves `/api/v2/search/tags` (and `/api/metrics/query` or `/api/metrics/query_range` if `service_graph_enabled` is on). An older Tempo, disabled metrics generator, or proxy rewriting paths will show up exactly like this. And if tag values look thin, check `allowed_tags`, `tag_value_names`, `max_tag_values_per_tag`, `stale_after`, and `lookback` before blaming Tempo. Non-allowlisted tags are intentionally skipped, and a one-hour window on a quiet service can legitimately return very little.

Stuck after that? Run the binary locally with the activation's config and `request.example.json` (adjusted to your target), then read the result JSON next to the stderr line. That pair answers most questions.

## Build, test, and release

```bash
make ci          # lint + test + race
make lint        # vet, golangci-lint, format diff, tidy diff, 500-line cap
make test        # go build ./... and go test ./... -count=1
make race        # race tests plus the coverage floor (90%)
make actionlint  # workflow lint
docker build -t eshu-collector-tempo:local .
```

CI in `.github/workflows/ci.yml` is the authority. `make ci` mirrors it closely enough for local work.

Releases flow from `.github/workflows/release.yml` on `main` pushes and version tags. Pull requests publish nothing, and the workflow deploys nothing. A `main` push gets moving `main`, `latest`, and `sha-<full-sha>` tags. A version tag must equal `v` plus `metadata.version` from `manifest.yaml` (a pre-release suffix is fine) and point at the protected `main` head. The job builds `linux/amd64`, pushes to GHCR, signs the digest with keyless cosign, and attaches SLSA provenance and an SPDX SBOM attestation. It needs no secret beyond the job's `GITHUB_TOKEN`. Grab the digest reference from the job summary for your activation.

## SDK pins

Copied from `go.mod`, which wins any disagreement. No `replace` directives.

| Module | Pin |
| --- | --- |
| `github.com/eshu-hq/eshu-sdk/collector` | `v0.6.1` |
| `github.com/eshu-hq/eshu-sdk/factschema` | `v0.4.0` |
| `github.com/eshu-hq/eshu-sdk/otel` | `v0.1.0` |
| `github.com/eshu-hq/eshu-sdk/runtimecontract` | `v0.6.1` |
| `go.opentelemetry.io/otel` | `v1.48.0` |
| `gopkg.in/yaml.v3` | `v3.0.1` |

Go `1.26.12`, per `go.mod`. One leftover gap: older notes flagged that the pinned `factschema` line had no per-kind schema-version helper, so the locked `1.0.0` map lives in `tempo/schema.go`. Check that file before you assume the SDK provides one now.
