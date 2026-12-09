# MCP Operator

> Warning, this is a proof of concept - Do not use in any way

A [Model Context Protocol](https://modelcontextprotocol.io) (MCP)
server in Go that dynamically exposes Kubernetes custom resources
(`BuraRunTask`) as MCP tools. Both the AI agent and this server run inside
Kubernetes, sharing a per-agent `ReadWriteMany` (RWX) `PersistentVolumeClaim`
mounted at `/workspace`.

Every `BuraRunTask` in the watched namespace maps to exactly one MCP tool.
When an agent calls a tool, bura-mcp:

1. validates the call's arguments against the task's parameter schema,
2. verifies the caller's workspace PVC exists (claim name from the
   `X-Bura-Workspace-Claim` request header),
3. creates a `batch/v1` `Job` that runs the task with the PVC mounted,
4. streams `notifications/progress` as the pod transitions
   (`Pending` → `ContainerCreating` → `Running` → `Succeeded`/`Failed`),
5. tail-truncates the `task-runner` container's logs to the task's
   `maxOutputBytes` and returns them as the tool result
   (`isError: true` on failure or timeout), and
6. deletes the Job (`PropagationPolicy: Background`).

`notifications/tools/list_changed` is emitted to all connected sessions
whenever a `BuraRunTask` is created, updated or deleted.

## Architecture

```mermaid
flowchart LR
    subgraph agents["WATCH_NAMESPACE (per agent)"]
        A[AI agent pod]
        P[(RWX PVC<br/>workspace-agent-&lt;id&gt;)]
    end

    subgraph mcp["bura-mcp server"]
        S[MCP server<br/>Streamable HTTP / stdio]
        R[task registry<br/>list + watch]
        E[executor<br/>job lifecycle]
    end

    API[(kube-apiserver)]

    A -- "tools/call<br/>X-Bura-Workspace-Claim: workspace-agent-1" --> S
    S -- "notifications/progress,<br/>tools/list_changed" --> A
    R -- "watch BuraRunTasks" --> API
    E -- "create/get/watch/delete Jobs,<br/>watch Pods, pods/log" --> API
    E -- "mount PVC (PVCVolumeSource)" --> API
    P -. "shared RWX volume" .-> A
    P -. "mounted into" .-> J[task Job pod<br/>EXECUTION_NAMESPACE]
    J -.-> API
```

ASCII version:

```
┌───────────────┐  tools/call (HTTP + X-Bura-Workspace-Claim)   ┌──────────────┐
│   AI agent    │ ─────────────────────────────────────────────▶ │   bura-mcp   │
│   pod         │ ◀───────────────────────────────────────────── │   server     │
└──────┬────────┘  progress / list_changed notifications        └──────┬───────┘
       │                                                               │ watch BuraRunTask
       │ mount (RWX)                                     create Job / │ watch Pod / logs
       │                                                         ▼    ▼
┌──────┴───────┐                                            ┌──────────────────┐
│ RWX PVC      │◀────────── mount into task pod ────────────│  kube-apiserver  │
│ workspace-   │                                            └──────────────────┘
│ agent-<id>   │
└──────────────┘                                            ┌──────────────────┐
                                                            │ task Job pod     │
                                                            │ (EXECUTION_NS)   │
                                                            └──────────────────┘
```

> **Namespace note:** Kubernetes cannot mount a `PersistentVolumeClaim`
> across namespaces, so `EXECUTION_NAMESPACE` must be the same namespace the
> agents' workspace PVCs live in (it defaults to `WATCH_NAMESPACE`). The
> server verifies the claim exists there before scheduling the Job.

## Repository layout

```
cmd/bura-mcp/            command-line entrypoint (flags, signals, wiring)
internal/crd/            BuraRunTask Go types, scheme registration, defaults
internal/config/         configuration resolution (flags + env), validation
internal/k8s/            Kubernetes clients, workspace-claim helpers, task registry
internal/executor/       Job construction, watch/progress, log collection, cleanup
internal/mcp/            MCP server: tool rendering, argument validation, transports
deploy/crd/              CustomResourceDefinition (bura.io/v1alpha1)
deploy/rbac.yaml         ServiceAccount + namespace Role/RoleBinding
deploy/examples/         ready-to-apply BuraRunTask examples
```

## Setup

### 1. Install the CRD and RBAC

```sh
kubectl apply -f deploy/crd/buraruntask-crd.yaml
kubectl apply -f deploy/rbac.yaml   # adjust the namespace to your WATCH_NAMESPACE
```

### 2. Run the server

In cluster (the image runs as a non-root `scratch` container):

```sh
docker build -t bura-mcp:latest .
# push to your registry, then deploy with:
#   WATCH_NAMESPACE=bura-agents
#   EXECUTION_NAMESPACE=bura-agents   (optional; defaults to WATCH_NAMESPACE)
#   args: ["--transport=http", "--listen-addr=:8080"]
```

Locally (uses your kubeconfig; the cluster must be reachable):

```sh
export WATCH_NAMESPACE=bura-agents
go run ./cmd/bura-mcp --transport=http --listen-addr=:8080
```

The MCP endpoint is `http://<addr>:8080/mcp` (Streamable HTTP). For local
client testing over stdio:

```sh
WATCH_NAMESPACE=bura-agents BURA_FALLBACK_WORKSPACE_CLAIM=workspace-agent-1 \
  go run ./cmd/bura-mcp --transport=stdio
```

### 3. Try an example task

```sh
kubectl apply -f deploy/examples/helm-lint.yaml
kubectl apply -f deploy/examples/trivy-fs-scan.yaml
```

Both appear as MCP tools (`helm_lint`, `trivy_scan`) as soon as the server
watches them — no server restart needed.

## Configuration

| Flag | Env | Default | Description |
| --- | --- | --- | --- |
| `--transport` | `BURA_TRANSPORT` | `http` | `http` (Streamable HTTP) or `stdio` (local testing) |
| `--listen-addr` | `BURA_LISTEN_ADDR` | `:8080` | TCP address for the HTTP transport |
| `--endpoint-path` | `BURA_ENDPOINT_PATH` | `/mcp` | Streamable HTTP endpoint path |
| `--workspace-claim-header` | `BURA_WORKSPACE_CLAIM_HEADER` | `X-Bura-Workspace-Claim` | Request header carrying the caller's PVC claim name |
| `--fallback-workspace-claim` | `BURA_FALLBACK_WORKSPACE_CLAIM` | — | Claim name used when the header is absent (local testing only) |
| — | `WATCH_NAMESPACE` | *(required)* | Namespace whose `BuraRunTask` resources are exposed as tools |
| — | `EXECUTION_NAMESPACE` | `$WATCH_NAMESPACE` | Namespace `batch/v1` Jobs are created in |

Flags win over environment variables, which win over defaults. All
diagnostics are logged as JSON to **stderr** (stdout is reserved for the MCP
protocol in stdio mode).

## Authoring a `BuraRunTask`

Platform teams add a new tool by applying one CR — the server picks it up via
its watch and emits `notifications/tools/list_changed`:

```yaml
apiVersion: bura.io/v1alpha1
kind: BuraRunTask
metadata:
  name: helm-lint            # any DNS-1123 name; unique per namespace
  namespace: bura-system
spec:
  toolName: helm_lint        # the MCP tool name agents see (unique!)
  description: >-            # shown to the LLM so it knows when to call this
    Lint a Helm chart in the agent workspace ...
  timeoutSeconds: 120        # default 300 — also the Job's activeDeadlineSeconds
  ttlSecondsAfterFinished: 60 # default 60 — Job cleanup safety net
  maxOutputBytes: 16384      # default 32768 — tail-truncation limit for output
  workspace:                 # optional; defaults shown
    enabled: true
    mountPath: /workspace
    readOnly: true
    # subPath: charts        # optional relative subpath within the PVC
  parameters:                # become the tool's JSON Schema inputSchema
    - name: chart_path       # argument key (identifier)
      type: string           # string | integer | boolean
      description: Path to the chart.
      required: true         # default false
      # default: "."         # optional default (string in the CRD)
      envVar: CHART_PATH     # environment variable injected into the container
  runner:
    image: alpine/helm:3.16.1
    command: [/bin/sh, "-c"]
    args: ['cd /workspace && helm lint "${CHART_PATH}"']
    # serviceAccountName: bura-runner   # optional least-privilege SA
    # securityContext:                  # optional
    #   runAsUser: 65534                # set → runAsNonRoot is enforced too
    #   fsGroup: 65534
    # resources:                        # optional standard k8s requests/limits
    #   requests: {cpu: 100m, memory: 128Mi}
    #   limits: {cpu: 500m, memory: 512Mi}
```

Rules enforced by the CRD schema and re-checked in Go:

- `toolName` must be unique across the namespace and match
  `^[a-zA-Z0-9][a-zA-Z0-9_-]*$` (≤ 64 chars). Duplicates are skipped with a
  logged error.
- `parameters[].name` and `parameters[].envVar` must be identifiers
  (`^[a-zA-Z_][a-zA-Z0-9_]*$`). Values are injected by Kubernetes as
  environment variables — bura-mcp never interpolates them into a command
  line itself. Quote variables (`"${CHART_PATH}"`) inside `sh -c` scripts.
- Argument values are type-checked against the declared parameter type;
  unknown arguments are rejected; missing required arguments are reported.
- The container always runs as `task-runner`; logs are read from that
  container only, so service-mesh sidecars are ignored.
- Jobs are created with `generateName: bura-task-<toolName>-`,
  `backoffLimit: 0`, the tool-name portion of the generated name is
  sanitized to DNS-1123 (e.g. `helm_lint` → `bura-task-helm-lint-…`).

See `deploy/examples/` for two ready-to-apply tasks (`helm_lint`,
`trivy_scan`).

## Configuring the workspace PVC header (agents)

Each agent owns a dedicated RWX PVC (e.g. `workspace-agent-<id>`) mounted at
`/workspace`. Agents identify their claim by sending the
`X-Bura-Workspace-Claim` header with every MCP request:

```jsonc
// Agent-side MCP client configuration (Streamable HTTP transport)
{
  "mcpServers": {
    "bura": {
      "url": "http://bura-mcp.bura-system.svc.cluster.local:8080/mcp",
      "headers": {
        "X-Bura-Workspace-Claim": "workspace-agent-42"
      }
    }
  }
}
```

- The claim name is validated against the strict DNS-1123 subdomain regex and
  verified to exist in the execution namespace **before** the Job is
  scheduled; a missing/invalid claim produces a descriptive tool error.
- The PVC is mounted with the standard
  `PersistentVolumeClaimVolumeSource`, honoring `readOnly` and `subPath` —
  nothing storage-backend specific (NFS, CephFS, …) is referenced anywhere in
  the CRD or Go code.
- For local stdio testing (no HTTP headers available), set
  `--fallback-workspace-claim` / `BURA_FALLBACK_WORKSPACE_CLAIM`.

## Security notes

- The server container is `FROM scratch`, runs as UID/GID 65532, and carries
  only CA certificates.
- RBAC is namespace-scoped and least-privilege: `get/list/watch` on
  `buraruntasks` and `persistentvolumeclaims`; `create/get/list/watch/delete`
  on `jobs`; `get/list/watch` on `pods` and `pods/log`. Nothing else.
- Tasks run with `backoffLimit: 0`, `restartPolicy: Never` and a hard
  `activeDeadlineSeconds`; `ttlSecondsAfterFinished` is a cleanup safety net
  behind the server's own post-run deletion.
- Set `runner.securityContext.runAsUser` to also enforce `runAsNonRoot` on
  the pod, and give tasks a dedicated `serviceAccountName` with no API
  permissions when the task does not need cluster access.

## Development

```sh
make vet    # go vet ./...
make test   # go test ./...   (unit tests use client-go fake clientsets; no cluster needed)
make build  # static binary in bin/bura-mcp
make docker # build the scratch image
```

Requires Go ≥ 1.25.5 (the toolchain is selected automatically via
`GOTOOLCHAIN=auto`).
