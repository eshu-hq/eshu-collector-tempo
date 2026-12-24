# eshu-collector-tempo

Status: pre-release. It isn't the live Tempo producer for Eshu yet, and Eshu core still owns admission and storage.

This collector peeks at a live Tempo target and tells Eshu which trace tags and services show up there, and whether the data still looks fresh. It reports back as facts, Eshu's small checked evidence records. Spans and trace payloads stay in Tempo where they belong.

```mermaid
flowchart LR
    A["Tempo API"] --> B["This collector"]
    B --> C["Eshu extension host"]
    C --> D["Eshu core"]
```

In words: Tempo answers a few tag questions, this collector tidies the answers into facts, the host checks them, and core stores what's admitted. The host asks one claim at a time. If "claim" is new to you, read it as one bounded unit of work.

## Is this the tool you want?

Yes, if Eshu needs live evidence about trace tag coverage, like which services a Tempo target has actually seen lately.

No, if you're hoping to fetch traces for a person, run TraceQL trace searches, or stand in for Tempo. This collector reads tag metadata and, when `service_graph_enabled` is set, aggregate TraceQL metrics for service-graph edges. It never fetches spans and never writes to Tempo.

## Trying it in a minute

The host normally runs the binary, but a local smoke run takes one line with a recorded request:

```bash
go run ./cmd/collector < request.json > result.json
```

You'll get one result on stdout for the one request on stdin. For a real deployment, seed the release image and fill in an activation from `config.example.yaml`. [docs/guides/operations.md](docs/guides/operations.md) and [docs/reference/configuration.md](docs/reference/configuration.md) walk you through both.

## Docs, in reading order

| If you're… | Start with |
| --- | --- |
| curious how tags become facts | [docs/architecture/README.md](docs/architecture/README.md) |
| writing an activation file | [docs/reference/configuration.md](docs/reference/configuration.md) |
| deploying or debugging | [docs/guides/operations.md](docs/guides/operations.md) |

You'll also bump into [config.example.yaml](config.example.yaml), [manifest.yaml](manifest.yaml), and the [Dockerfile](Dockerfile) pretty quickly. That's expected.

## Sibling repos

- [eshu](https://github.com/eshu-hq/eshu): core, plus the extension host that runs this collector.
- [eshu-sdk](https://github.com/eshu-hq/eshu-sdk): the collector and fact-schema modules pinned here.
- [eshu-deploy](https://github.com/eshu-hq/eshu-deploy): deployment wiring for Eshu components.
- [Collector and Reducer Readiness](https://github.com/eshu-hq/eshu/blob/main/docs/public/reference/collector-reducer-readiness.md), [Start Here](https://github.com/eshu-hq/eshu/blob/main/docs/public/start-here.md), and the 31-repo [Repository Map](https://github.com/eshu-hq/eshu/blob/main/REPOSITORIES.md).

## The short version of the contract

Allowlisted structural tags in plaintext, everything else out. You'll learn which services, namespaces, and Kubernetes workloads a Tempo target serves (from an allowlist such as `service.name` and `k8s.deployment.name`), plus optional service-to-service call edges, without a single span, exemplar, or raw trace ID landing in a fact. The collector emits four kinds: `observability.source_instance`, `observability.observed_trace_signal`, `observability.service_graph_edge`, and `observability.coverage_warning`. If part of the read comes up short, the result says partial and tells you why.

Manifest version today is `0.1.3` for collector kind `tempo`.
Exact SDK pins and the release flow sit in [docs/guides/operations.md](docs/guides/operations.md).
If a fact kind ever changes, the manifest and [docs/architecture/README.md](docs/architecture/README.md) change together.

## Developing

Short version: `make ci` before you push. The longer version lives at the end of [docs/guides/operations.md](docs/guides/operations.md).

## Contributing, security, license

See [CONTRIBUTING.md](CONTRIBUTING.md) to contribute. The license is MIT; see [LICENSE](LICENSE). Source files also carry an SPDX MIT header. Report security problems privately through [GitHub Private Vulnerability Reporting](https://github.com/eshu-hq/eshu/security/advisories/new); see the [organization security policy](https://github.com/eshu-hq/.github/blob/main/SECURITY.md). Do not open a public issue for a vulnerability.
