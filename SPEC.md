# Project Specification: `bura-mcp` — Kubernetes Job-Backed MCP Server

Build a production-grade Model Context Protocol (MCP) server in **Go** that dynamically exposes Kubernetes Custom Resources (`BuraRunTask`) as MCP tools. Both the AI agent and this MCP server run inside Kubernetes, sharing a per-agent `ReadWriteMany` (RWX) `PersistentVolumeClaim` mounted at `/workspace` (provisioned via CSI—initially NFS, later CephFS).

---

## 1. Core Architecture & Constraints

- **Language & Runtime:** Go (latest stable), compiled statically (`CGO_ENABLED=0`) into a `FROM scratch` container image (include CA certificates and non-root user/group definitions in the multi-stage `Dockerfile`).
- **Transport:** Support **Streamable HTTP** (and/or SSE) as the primary transport for in-cluster agent-to-MCP communication, plus `stdio` behind a CLI flag (`--transport=http|stdio`) for local testing.
- **Dynamic Tool Discovery:** Use `client-go` (or `controller-runtime` cache/informers) to watch `BuraRunTask` resources in a configured namespace (`WATCH_NAMESPACE`).
  - Every `BuraRunTask` maps to one MCP tool (`tools/list`).
  - Whenever a `BuraRunTask` is created, updated, or deleted, emit `notifications/tools/list_changed` to connected MCP sessions.
- **Storage-Agnostic Workspace Mounting:**
  - Each calling agent owns a dedicated RWX `PersistentVolumeClaim` (e.g., `workspace-agent-<id>`).
  - Resolve the caller's PVC name from an HTTP request header (e.g., `X-Bura-Workspace-Claim`, validated against a strict DNS-1123 regex and verified to exist in the target namespace before scheduling) or a configurable fallback flag for local testing.
  - Mount that PVC into the spawned `batch/v1` `Job` pod at the `mountPath` defined in the `BuraRunTask` (default `/workspace`), respecting `readOnly` and `subPath` if specified.
  - Do not hardcode NFS or CephFS specifics in the CRD or Go code—rely strictly on standard Kubernetes `PersistentVolumeClaimVolumeSource` and pod `securityContext` (`fsGroup`, `runAsNonRoot`).

---

## 2. Custom Resource Definition (`BuraRunTask`)

Include the CRD manifest (`deploy/crd/buraruntask-crd.yaml`) in the codebase under API group `bura.io/v1alpha1`, `Namespaced` scope, plural `buraruntasks`, singular `buraruntask`, shortName `brt`.

### CRD Schema (`spec`)
- `toolName` (string, required): MCP tool name exposed to agents (e.g., `helm_lint`, `trivy_scan`).
- `description` (string, required): Clear description used in the MCP tool definition so the LLM knows when and how to call it.
- `timeoutSeconds` (integer, optional, default `300`): Maximum runtime before the MCP server cancels and cleans up the Job.
- `ttlSecondsAfterFinished` (integer, optional, default `60`): Cleanup TTL on the `batch/v1` `Job`.
- `maxOutputBytes` (integer, optional, default `32768`): Tail-truncation limit for stdout/stderr returned to the agent so large logs do not overflow context windows.
- `workspace` (object, optional):
  - `enabled` (boolean, default `true`): Whether to mount the agent's workspace PVC.
  - `mountPath` (string, default `"/workspace"`): Mount path inside the Job container.
  - `readOnly` (boolean, default `true`): Mount PVC as read-only when the task does not need to write files.
  - `subPath` (string, optional): Optional relative subpath within the PVC.
- `parameters` (array of objects, optional): Typed inputs converted into the MCP tool's JSON Schema (`inputSchema`):
  - `name` (string, required): Parameter key in MCP `arguments`.
  - `type` (string, required, enum: `string`, `integer`, `boolean`): JSON Schema type.
  - `description` (string, required): Parameter description for the LLM.
  - `required` (boolean, default `false`): Whether the parameter is required in JSON Schema.
  - `default` (string, optional): Default value if omitted by caller.
  - `envVar` (string, required): Environment variable name injected into the Job container (sanitize/validate inputs before injection).
- `runner` (object, required):
  - `image` (string, required): Container image to run.
  - `command` (`[]string`, optional): Container entrypoint override.
  - `args` (`[]string`, optional): Container args.
  - `serviceAccountName` (string, optional): Dedicated ServiceAccount for least-privilege execution.
  - `securityContext` (object, optional): Pod/container security settings (`runAsUser`, `fsGroup`).
  - `resources` (object, optional): Standard Kubernetes `requests` and `limits` for CPU and memory.

---

## 3. Tool Execution Lifecycle (`tools/call`)

When an MCP client invokes a tool backed by a `BuraRunTask`:
1. **Validate:** Verify the `BuraRunTask` exists, validate incoming `arguments` against its `parameters` schema, and validate the caller's workspace PVC claim name.
2. **Create Job:** Create a `batch/v1` `Job` in `EXECUTION_NAMESPACE` (defaulting to `WATCH_NAMESPACE`) with:
   - `generateName: "bura-task-<toolName>-"`, `backoffLimit: 0`, `activeDeadlineSeconds: spec.timeoutSeconds`, `ttlSecondsAfterFinished: spec.ttlSecondsAfterFinished`.
   - Labels (`bura.io/task: <cr-name>`, `bura.io/managed-by: bura-mcp`).
   - Parameter values injected as `EnvVar` entries on the primary container (`name: task-runner`).
   - Caller's PVC mounted at `spec.workspace.mountPath` if `spec.workspace.enabled` is true.
3. **Watch & Stream Progress:** Watch the `Job` and its `Pod` via the Kubernetes Watch API. Emit MCP progress notifications (`notifications/progress`) as the Pod transitions (`Pending` -> `ContainerCreating` -> `Running` -> `Succeeded`/`Failed`) so the client does not time out during image pulls or scans.
4. **Collect Logs & Return:**
   - Once the `Pod` terminates, read logs specifically from the `task-runner` container (ignoring any service mesh sidecars).
   - Tail-truncate output to `spec.maxOutputBytes` (prepending a truncation notice if trimmed).
   - Return the output as MCP `CallToolResult` text content, setting `isError: true` if the Job failed or timed out.
   - Delete the `Job` (`PropagationPolicy: Background`) after logs are retrieved (relying on `ttlSecondsAfterFinished` as a safety net).

---

## 4. Deliverables Required in the Repository

Generate a clean, idiomatic Go repository containing:
1. **`cmd/bura-mcp/main.go`** & **`internal/`** packages (`crd`, `k8s`, `mcp`, `executor`) with unit tests (using `client-go` fake clientset for Job creation and log retrieval tests).
2. **`deploy/crd/buraruntask-crd.yaml`**: Complete CustomResourceDefinition YAML with OpenAPI v3 validation schema.
3. **`deploy/rbac.yaml`**: Namespace-scoped `Role` and `RoleBinding` granting least-privilege permissions (`get/list/watch` on `buraruntasks` and `persistentvolumeclaims`; `create/get/list/watch/delete` on `jobs`; `get/list/watch` on `pods` and `pods/log`).
4. **`deploy/examples/`**: Two ready-to-apply `BuraRunTask` examples:
   - `helm-lint.yaml` (runs `helm lint` on a chart path in `/workspace`).
   - `trivy-fs-scan.yaml` (runs `trivy fs` security scan on `/workspace` and returns high/critical findings).
5. **`Dockerfile`**: Multi-stage build producing a `FROM scratch` image.
6. **`README.md`**: Setup instructions, architecture diagram (ASCII/Mermaid), how platform teams author new `BuraRunTask` CRs, and how agents configure the workspace PVC header.