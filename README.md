# eshu-collector-tempo

This collector reads a live Tempo target and tells Eshu which trace tags and services show up there, and whether the data still looks fresh. It reports back as facts, Eshu's small checked evidence records. Spans and trace payloads stay in Tempo.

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

- `token_env` names an environment variable holding a bearer token. When set, every Tempo request sends `Authorization: Bearer <token>`. Leave it empty for an unauthenticated Tempo and no `Authorization` header is sent. Naming a variable that is unset or empty fails before any provider contact.
- `tenant_id` sets a tenant directly, or `tenant_id_env` names an environment variable holding it and wins when both are set. When present, every request sends `X-Scope-OrgID: <tenant>`. Leave both empty for a single-tenant Tempo.

There is no basic-auth, API-key, or custom-header setting. Give the token read-only access only: it needs `GET` on `/api/v2/search/tags` and `/api/v2/search/tag/{tag}/values`, plus `/api/echo` when `freshness_probe_enabled` is set and `/api/metrics/query` (or `/api/metrics/query_range`) when `service_graph_enabled` is set. On Grafana Cloud, issue an Access Policy token with the `traces:read` scope and set the tenant to your stack's tenant ID. That scope is the minimum, but the direct Grafana Cloud Tempo endpoints (`tempo-prod-*.grafana.net`) expect HTTP Basic Auth (`<instance_id>:<token>`), not a bare bearer token, so sending `Authorization: Bearer` straight to them returns `401`. Put an auth-terminating gateway or proxy that accepts bearer tokens in front of this bearer-only collector for Grafana Cloud targets.

## Docs

- [Architecture](docs/architecture/README.md): how tags become facts.
- [Configuration](docs/reference/configuration.md): every activation setting.
- [Facts](docs/reference/facts.md): the four emitted kinds and SDK pins.
- [Operations](docs/guides/operations.md): install, seed, deadlines, troubleshooting.

## Sibling repos

- [eshu](https://github.com/eshu-hq/eshu): core, plus the extension host that runs this collector.
- [eshu-sdk](https://github.com/eshu-hq/eshu-sdk): the collector and fact-schema modules pinned here.
- [eshu-deploy](https://github.com/eshu-hq/eshu-deploy): deployment wiring for Eshu components.

## Contract summary

Allowlisted structural tags in plaintext, everything else out. You learn which services, namespaces, and Kubernetes workloads a Tempo target serves (from an allowlist such as `service.name` and `k8s.deployment.name`), plus optional service-to-service call edges, without a span, exemplar, or raw trace ID landing in a fact. The collector emits `observability.source_instance`, `observability.observed_trace_signal`, `observability.service_graph_edge`, and `observability.coverage_warning`. If part of the read comes up short, the result says partial and tells you why.

The manifest version is `0.1.3` for collector kind `tempo`; see [manifest.yaml](manifest.yaml).

## Developing

Run `make ci` before you push. Details are at the end of the [operations guide](docs/guides/operations.md).

## Contributing, security, license

See [CONTRIBUTING.md](CONTRIBUTING.md) to contribute. The license is MIT; see [LICENSE](LICENSE). Report security problems privately through [GitHub Private Vulnerability Reporting](https://github.com/eshu-hq/eshu/security/advisories/new); see the [organization security policy](https://github.com/eshu-hq/.github/blob/main/SECURITY.md). Do not open a public issue for a vulnerability.
