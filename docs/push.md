# Jetlag as a SlopKit Push add-on

[SlopKit Push](https://gitlab.techtailors.net/slopkit/push) deploys apps from a `deploy.nix` onto k3s (Nix, Kubenix, Traefik, cert-manager). Jetlag's Kubernetes support has two parts, and Push can express one of them.

| Part | Needs | In Push? |
|---|---|---|
| Gateway (Deployment, port 7420, no privilege) | a `dockerfile` app with one component | **Yes**: [`deploy/push/deploy.nix`](../deploy/push/deploy.nix) |
| Node agents (DaemonSet, `hostPID`, `CAP_SYS_PTRACE`, `CAP_DAC_OVERRIDE`) and RBAC | `DaemonSet`, `hostPID`, a service account and a Role | **No**: `deploy.nix` produces Deployments, with `privileged` as the only security option and no RBAC |

So the add-on is the gateway as a Push app, plus a kustomize overlay that applies the agents into the namespace Push creates for it. This repository does not change Push.

## Enable it

1. **Token.** Create a GitLab CI/CD variable `JETLAG_TOKEN` (masked) on the Jetlag project. Generate it with `openssl rand -hex 32`.
2. **Deploy the gateway.** `.gitlab-ci.yml` as for any Push app (always `@main`):

   ```yaml
   include:
     - component: $CI_SERVER_FQDN/slopkit/push/deploy@main
       inputs:
         deploy_nix: deploy/push/deploy.nix
         push_root_domain: slopkit.dev
   deploy:
     extends: .push:deploy
   ```

   Allowlist the Jetlag project on `slopkit/push`'s job tokens, and set the group deploy token for pulling the image (`REGISTRY_PULL_USER`/`REGISTRY_PULL_PASSWORD`), as for any app. `app.name = "slopkit-jetlag"` is the namespace. The component builds `deploy/Dockerfile`; set `CONTAINER_PLATFORM=linux/amd64`. `localOnly = true` keeps it off the public internet (Traefik LAN-only middleware). The gateway's default command comes from the Dockerfile, and `JETLAG_GATEWAY=1` and `POD_NAMESPACE` come from `deploy.nix`'s `env`.
3. **Deploy the agents.** Once, and again when the image tag or manifests change, with a kubeconfig for the same cluster:

   ```sh
   kubectl -n slopkit-jetlag create secret generic jetlag-token --from-literal=token="$JETLAG_TOKEN"
   kubectl apply -k deploy/push/agent
   ```

   The overlay reuses [`deploy/kubernetes`](../deploy/kubernetes) with the namespace `slopkit-jetlag`, and binds the gateway's Role to the `default` service account that Push runs apps as. Pin the DaemonSet's image to the tag Push built (`registry.../slopkit/jetlag`): the DaemonSet and the gateway must run the same version.
4. **Use it.** The gateway's address is the app's domain (`slopkit-jetlag.<root domain>`, LAN only) or the Service inside the cluster. Hunt: `JETLAG_URL=https://... JETLAG_TOKEN=...`; then `k8s:<namespace>/<selector>` Targets work as in [kubernetes.md](kubernetes.md).

## What Push needs for this to be a one-step add-on

Written down for the Push maintainers; nothing was changed there:

- A way to declare a `DaemonSet` component, or `hostPID`, and `securityContext.capabilities.add`, in `app.components`.
- A service account per app, with `rules` for a Role or ClusterRole (read pods).
- Arguments or a command for a component (here `deploy.nix`'s `env` and the Dockerfile's default command stand in).
- An optional Secret shared with a DaemonSet in the same namespace (here created by hand with `kubectl`).

## What was verified

`deploy.nix` evaluates with `nix-instantiate` and has the shape of the Push apps in the skill's examples (`app.name`, `type`, `env` from `variables`, one component with `port`, `healthPath`, `localOnly`); `kubectl kustomize deploy/push/agent` renders every object in `slopkit-jetlag` with the Role bound to `default`. It has not been deployed to a Push cluster: no access to one, and the Push repository was not read, only the `slopkit-push` skill. Check `modules/app.nix` there for the exact option names before the first deploy.
