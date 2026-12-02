# Kubernetes Targets

A Target of the form `k8s:<namespace>/<label-selector>` selects the pods of a namespace that match a label selector, and so every process in their containers:

```sh
jetlag shift --server $JETLAG_URL --target k8s:shop/app=api --offset 30d
jetlag status --server $JETLAG_URL --target 'k8s:shop/app.kubernetes.io/name=api,tier in (web,worker)'
```

The selector is whatever `kubectl -l` takes, and may contain slashes (the namespace ends at the first one). A process that starts later in a matching pod (a restarted container, a new replica) is shifted too while a server runs, as for cgroup Targets: the reconciler resolves the Target again every `--reconcile-interval`.

## How it works

A pod runs on one node, and Jetlag can only change processes it can see and ptrace, so each node runs a **node agent** and a **gateway** sits in front of them:

```
Hunt / jetlag CLI ──► gateway (Deployment) ──► agent on node 1 ──► ptrace its pods' processes
                                           └─► agent on node 2 ──► ...
```

- The **node agent** is `jetlag serve --node $NODE_NAME` as a DaemonSet with `hostPID: true` and `CAP_SYS_PTRACE` (no other privilege). For a `k8s:` Target it asks the Kubernetes API for the matching pods scheduled on its own node (`fieldSelector=spec.nodeName=...`), takes each container's ID from the pod status, and finds the processes whose `/proc/<pid>/cgroup` contains that ID. That works for containerd, CRI-O and Docker with either cgroup driver, and needs no runtime socket. The pause (sandbox) container is not in the pod status, so its process is never touched. Then it shifts them like any other process.
- The **gateway** is `jetlag serve --gateway`. It finds the agents (running pods of the DaemonSet, by label), sends the same request to all of them, and merges the answers: each process in a result carries its `pod` and `node`, because pids repeat across nodes. An agent it cannot reach is a warning and makes the result not OK. It serves `k8s:` Targets only; `pid:`, `tree:` and `cgroup:` Targets go to an agent.
- Both read pods through the API server with their service account (`--kube-api URL` instead, such as `kubectl proxy`, for outside a cluster). Nothing is written to the cluster.

An agent keeps no state besides the list of Targets to reconcile, held in memory: restarting it forgets them, although the processes stay shifted. `reset` through the gateway uninstalls on every node.

## Deploy

```sh
docker build -f deploy/Dockerfile -t registry.techtailors.net/slopkit/jetlag:v0.1.0 . && docker push ...

kubectl apply -f deploy/kubernetes/namespace.yaml
kubectl -n jetlag-system create secret generic jetlag-token --from-literal=token="$(openssl rand -hex 32)"
kubectl apply -k deploy/kubernetes        # or: kustomize with your image tag (see kustomization.yaml)
```

| File | What |
|---|---|
| `namespace.yaml` | `jetlag-system` |
| `rbac/rbac.yaml` | service accounts; the agent may `get`/`list` pods cluster-wide (narrow it to Roles per namespace if needed), the gateway only in its own namespace |
| `agent/daemonset.yaml` | the node agent: `hostPID`, `CAP_SYS_PTRACE` only, not privileged, runtime-default seccomp, read-only root |
| `agent/networkpolicy.yaml` | optional: only the gateway reaches the agents |
| `gateway/gateway.yaml` | Deployment (no privilege) and the Service `jetlag.jetlag-system:7420` |

Reach it:

```sh
kubectl -n jetlag-system port-forward svc/jetlag 7420 &
export JETLAG_URL=http://127.0.0.1:7420 JETLAG_TOKEN=$(kubectl -n jetlag-system get secret jetlag-token -o jsonpath='{.data.token}' | base64 -d)
jetlag resolve --target k8s:shop/app=api     # dry run: lists pod, node and pid of each process
```

The agents and the gateway refuse to listen beyond loopback without a token, and the same token covers client to gateway and gateway to agent. The API is plain HTTP inside the cluster: use a NetworkPolicy, or a mesh, if pod traffic is not trusted.

## Limits and warnings

- **Close to root on the node.** `hostPID` with `CAP_SYS_PTRACE` can change any process on the node. Deploy it to Controlled Environments only. Some clusters need an AppArmor or SELinux exception for ptrace, and `kernel.yama.ptrace_scope=3` makes it impossible.
- x86-64 nodes only (epochd). arm64 nodes: the DaemonSet pods would start and fail every injection.
- Processes of a container that is not in the pod's `containerStatuses` yet are found on the next reconcile pass, not instantly.
- Distroless and static binaries are fine; processes that call `prctl(PR_SET_DUMPABLE, 0)` and setuid programs are not.
- Following (`jetlag run`) does not exist here: a Kubernetes Target is shifted through the reconciler, with the short window that has.

## What was verified

Everything runs without a cluster, because none could be started here (no `kind`/`k3d`/`k3s`, no sudo). The checks:

- Parsing and resolution against a fake `/proc` and fake pod lists: containers matched through systemd and cgroupfs style paths, sidecars, a worker child, the pause container left out, pods on other nodes, pending pods, unknown containers, Jetlag's own process.
- The pod client against an HTTP fake of the API server: path, label and field selectors, bearer token, errors.
- The gateway against fake agents: merging, pids repeating across nodes, a dead agent, no agents, every agent refusing.
- **For real on this machine:** a process in its own cgroup scope (`systemd-run --user --scope`) is found through its real `/proc/<pid>/cgroup` by the agent code, listing pods from a fake API server, shifted by 30 days, read back, and reset. See `TestK8sTargetAgainstARealProcessInItsOwnCgroup`.
- The manifests: `kubectl kustomize` renders them, and a test checks the flags they pass exist, the names, labels and ports agree, and the agent has exactly `SYS_PTRACE`.

Not verified: a real cluster (kubelet container IDs, the API server's TLS and RBAC, the DaemonSet scheduling, ptrace across a real container boundary under the runtime's seccomp and AppArmor). Run the steps above on a throwaway cluster before relying on it.
