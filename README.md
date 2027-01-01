# eshu-collector-tempo

This collector reads a live Tempo target and tells Eshu which trace tags and services show up there, and whether the data still looks fresh. It reports back as facts, Eshu's small checked evidence records. Spans and trace payloads stay in Tempo.

In Eshu's end-to-end context graph, this collector maps distributed trace service-to-service call edges and allowlisted workload metadata into Eshu's runtime service graph, linking observed runtime traffic back to the repositories, deployments, and supply-chain dependencies that run them.

```mermaid
flowchart LR
    A["Tempo API"] --> B["This collector"]
    B --> C["Eshu extension host"]
    C --> D["Eshu core"]
```

In words: Tempo answers a few tag questions, this collector tidies the answers into facts, the host checks them, and core stores what it accepts. The host asks one claim at a time. A claim is one bounded unit of work.

## Is this the tool you want?

Yes, if Eshu needs live evidence about trace tag coverage, such as which services a Tempo target has seen lately.

No, if you want to fetch traces for a person, run TraceQL trace searches, or stand in for Tempo. This collector reads tag metadata and, when `service_graph_enabled` is set, aggregate TraceQL metrics for service-graph edges. It never fetches spans and never writes to Tempo.

## Quickstart

The host normally runs the binary, but you can run one claim locally with the committed example request. It targets a local Tempo at `http://127.0.0.1:3200` with no token:

```bash
go run ./cmd/collector --sdk-stdio < request.example.json
```

You get one JSON result on stdout for the one request on stdin. With a local Tempo running, the result carries facts. Without one, the result reports the connection failure and the command still exits cleanly, which proves the harness end to end. To try a real target, edit `base_url` in a copy of [request.example.json](request.example.json) and add `token_env` or tenant settings as described under Authentication.

For a real deployment, seed the release image and fill in an activation from [config.example.yaml](config.example.yaml). The [operations guide](docs/guides/operations.md) and the [configuration reference](docs/reference/configuration.md) walk through both.

## Authentication

The collector supports exactly two credentials, both optional, and both can travel by environment variable name so secrets never sit in config files:

- `token_env` names an environment variable holding a bearer token. When set, every Tempo request sends `Authorization: Bearer <token>`. Leave it empty for an unauthenticated Tempo and no `Authorization` header is sent. Naming a variable that is unset or empty fails closed as `invalid_config` before any provider contact.
- `tenant_id` sets a tenant directly, or `tenant_id_env` names an environment variable holding it and wins when both are set. When present, every request sends `X-Scope-OrgID: <tenant>`. Leave both empty for a single-tenant Tempo.

There is no basic-auth, API-key, or custom-header setting. Non-loopback `base_url` targets must use `https://`; cleartext `http://` is accepted only for loopback hosts (`localhost`, `127.0.0.0/8`, `::1`).

## Required permissions and least-privilege token scopes

Grant the Tempo API token read-only access to trace search and (when enabled) TraceQL metrics endpoints only. The collector sends HTTP `GET` requests exclusively, never writes to Tempo, and never calls raw trace retrieval endpoints (`/api/traces/{id}` or `/api/search`).

| Access requirement | Endpoint / header | When used |
| --- | --- | --- |
| Tag discovery and allowlisted tag values | `GET /api/v2/search/tags`, `GET /api/v2/search/tag/{tag}/values` | Always |
| Freshness probe | `GET /api/echo` | Only when `freshness_probe_enabled: true` |
| Service-graph edges | `GET /api/metrics/query` (fallback: `GET /api/metrics/query_range`) | Only when `service_graph_enabled: true` |
| Multi-tenant isolation | `X-Scope-OrgID: <tenant>` header via `tenant_id` or `tenant_id_env` | Multi-tenant Tempo deployments |

On Grafana Cloud, issue an Access Policy token with only the `traces:read` scope and set the tenant to your stack's tenant ID. That scope is the minimum, but direct Grafana Cloud Tempo endpoints (`tempo-prod-*.grafana.net`) expect HTTP Basic Auth (`<instance_id>:<token>`), not a bare bearer token, so sending `Authorization: Bearer` straight to them returns `401` (surfaced as `permission_hidden`). Put an auth-terminating gateway or proxy that accepts bearer tokens in front of this bearer-only collector for Grafana Cloud targets.

## Docs

- [Eshu documentation](https://docs.geteshu.com/): central Eshu architecture, deployment, and collector guides, including the [Observability evidence contract](https://docs.geteshu.com/reference/observability-evidence/).
- [Architecture](docs/architecture/README.md): how tags become facts.
- [Configuration](docs/reference/configuration.md): every activation setting.
- [Facts](docs/reference/facts.md): the four emitted kinds and SDK pins.
- [Telemetry](docs/reference/telemetry.md): `eshu_dp_tempo_*` metrics, spans, W3C trace propagation, and canonical `stderr` logs.
- [Operations](docs/guides/operations.md): install, seed, deadlines, troubleshooting.

## Sibling repos

- [eshu](https://github.com/eshu-hq/eshu): core, plus the extension host that runs this collector.
- [eshu-sdk](https://github.com/eshu-hq/eshu-sdk): the collector and fact-schema modules pinned here.
- [eshu-deploy](https://github.com/eshu-hq/eshu-deploy): deployment wiring for Eshu components.

## Contract summary

Allowlisted structural tags in plaintext, everything else out. You learn which services, namespaces, and Kubernetes workloads a Tempo target serves (from an allowlist such as `service.name` and `k8s.deployment.name`), plus optional service-to-service call edges, without a span, exemplar, or raw trace ID landing in a fact. The collector emits `observability.source_instance`, `observability.observed_trace_signal`, `observability.service_graph_edge`, and `observability.coverage_warning`. If part of the read comes up short, the result says partial and tells you why.

The manifest version is `0.2.1` for collector kind `tempo`; see [manifest.yaml](manifest.yaml).

## Developing

Run `make ci` before you push. To run the offline producer-fixture conformance check directly:

```bash
go test ./... -run TestProducerFixtureConformance -count=1
```

Details on all `make` targets, image builds, and releases are at the end of the [operations guide](docs/guides/operations.md).

## Contributing, security, license

See [CONTRIBUTING.md](CONTRIBUTING.md) to contribute. The license is MIT; see [LICENSE](LICENSE). Report security problems privately through [GitHub Private Vulnerability Reporting](https://github.com/eshu-hq/eshu/security/advisories/new); see the [organization security policy](https://github.com/eshu-hq/.github/blob/main/SECURITY.md). Do not open a public issue for a vulnerability.
