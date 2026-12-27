# Jetlag on a real two-node cluster: k3s in two NixOS VMs, with AppArmor on, the
# runtime's default seccomp profile, and Pod Security set to `baseline` for every
# namespace that does not say otherwise. It applies deploy/kubernetes as it is.
#
#   nix build .#kubernetes-test -L        # needs KVM, about 6 GB of memory
{
  testers,
  lib,
  dockerTools,
  jetlag,
  nodejs-slim_26,
  writeTextDir,
  writeText,
}:
let
  jetlagImage = dockerTools.buildLayeredImage {
    name = "registry.techtailors.net/slopkit/jetlag";
    tag = "latest";
    config.Entrypoint = [ (lib.getExe jetlag) ];
  };

  # The product: a server that says what time it is, in its own process and in a
  # child that started with it.
  product = writeTextDir "product.js" ''
    const { fork } = require("node:child_process");
    if (process.argv[2] === "child") {
      process.on("message", () => process.send(Date.now()));
    } else {
      const child = fork(__filename, ["child"]);
      require("node:http").createServer(async (req, res) => {
        if (req.url === "/crash") process.exit(1);
        const answer = new Promise((done) => child.once("message", done));
        child.send("now");
        res.end(JSON.stringify({ main: Date.now(), child: await answer }));
      }).listen(8080);
    }
  '';
  productImage = dockerTools.buildLayeredImage {
    name = "test.local/product";
    tag = "local";
    config.Entrypoint = [
      (lib.getExe nodejs-slim_26)
      "${product}/product.js"
    ];
  };
  productPods =
    app: replicas:
    writeText "${app}.json" (
      builtins.toJSON {
        apiVersion = "apps/v1";
        kind = "Deployment";
        metadata = {
          name = app;
          namespace = "shop";
        };
        spec = {
          inherit replicas;
          selector.matchLabels = { inherit app; };
          template = {
            metadata.labels = { inherit app; };
            spec = {
              terminationGracePeriodSeconds = 0;
              topologySpreadConstraints = [
                {
                  maxSkew = 1;
                  topologyKey = "kubernetes.io/hostname";
                  whenUnsatisfiable = "DoNotSchedule";
                  labelSelector.matchLabels = { inherit app; };
                }
              ];
              containers = [
                {
                  name = "app";
                  image = "test.local/product:local";
                  imagePullPolicy = "Never";
                  securityContext = {
                    runAsUser = 1000;
                    runAsNonRoot = true;
                    allowPrivilegeEscalation = false;
                    capabilities.drop = [ "ALL" ];
                    seccompProfile.type = "RuntimeDefault";
                  };
                }
              ];
            };
          };
        };
      }
    );

  podSecurity = writeText "admission.json" (
    builtins.toJSON {
      apiVersion = "apiserver.config.k8s.io/v1";
      kind = "AdmissionConfiguration";
      plugins = [
        {
          name = "PodSecurity";
          configuration = {
            apiVersion = "pod-security.admission.config.k8s.io/v1";
            kind = "PodSecurityConfiguration";
            defaults = {
              enforce = "baseline";
              enforce-version = "latest";
            };
            exemptions.namespaces = [ "kube-system" ];
          };
        }
      ];
    }
  );

  token = "test-token";
  node =
    { config, pkgs, ... }:
    {
      virtualisation = {
        cores = 2;
        memorySize = 2560;
        diskSize = 4096;
      };
      security.apparmor = {
        enable = true;
        # What containerd's default profile includes.
        packages = [ pkgs.apparmor-profiles ];
        includes."tunables/global" = ''
          include "${pkgs.apparmor-profiles}/etc/apparmor.d/tunables/global"
        '';
      };
      # Where containerd looks for it; without it containers run unconfined.
      systemd.tmpfiles.rules = [
        "L+ /sbin/apparmor_parser - - - - ${lib.getExe' pkgs.apparmor-parser "apparmor_parser"}"
      ];
      systemd.services.k3s = {
        path = [ pkgs.apparmor-parser ];
        after = [
          "systemd-tmpfiles-setup.service"
          "apparmor.service"
        ];
      };
      networking.firewall.enable = false;
      environment.systemPackages = [
        pkgs.kubectl
        pkgs.jq
        jetlag
      ];
      environment.sessionVariables.KUBECONFIG = "/etc/rancher/k3s/k3s.yaml";
      services.k3s = {
        enable = true;
        inherit token;
        nodeIP = config.networking.primaryIPAddress;
        images = [
          config.services.k3s.package.airgap-images
          jetlagImage
          productImage
        ];
        extraFlags = [ "--flannel-iface eth1" ];
      };
    };
in
testers.runNixOSTest {
  name = "jetlag-kubernetes";
  # Only the agent node needs `nodes`, for the server's address.
  nodes.server = {
    imports = [ node ];
    services.k3s = {
      role = "server";
      disable = [
        "coredns"
        "local-storage"
        "metrics-server"
        "servicelb"
        "traefik"
      ];
      extraFlags = [ "--kube-apiserver-arg=admission-control-config-file=${podSecurity}" ];
    };
  };
  nodes.agent =
    { nodes, ... }:
    {
      imports = [ node ];
      services.k3s = {
        role = "agent";
        serverAddr = "https://${nodes.server.networking.primaryIPAddress}:6443";
      };
    };

  testScript = ''
    import json, time

    DAY = 24 * 3600
    start_all()
    server.wait_until_succeeds("kubectl get node agent", timeout=300)
    server.succeed("kubectl wait --for=condition=Ready node --all --timeout=180s")

    def pods(app):
        out = json.loads(server.succeed(f"kubectl -n shop get pods -l app={app} -o json"))
        return [p for p in out["items"] if "deletionTimestamp" not in p["metadata"]]

    def offsets(app):
        """How many days ahead each process of each pod of the app thinks it is."""
        days = {}
        for p in pods(app):
            ip = p["status"]["podIP"]
            clock = json.loads(server.succeed(f"curl -sSf --max-time 5 http://{ip}:8080/"))
            real = float(server.succeed("date +%s.%N"))
            for name, ms in clock.items():
                days[f'{p["metadata"]["name"]}/{name}'] = round((ms / 1000 - real) / DAY, 2)
        return days

    def expect(app, days, processes):
        got = offsets(app)
        assert len(got) == processes, f"{app}: {got}"
        assert all(d == days for d in got.values()), f"{app}: want {days} days, got {got}"

    def jetlag(command):
        status, out = server.execute(f"jetlag {command} --server http://127.0.0.1:7420 --token-file /tmp/token --json")
        if status != 0:
            print(out)
        return json.loads(out)

    with subtest("the product and Jetlag start"):
        server.succeed("kubectl create namespace shop")
        server.succeed("kubectl apply -f ${productPods "api" 2} -f ${productPods "other" 2}")
        server.succeed("kubectl apply -f ${../deploy/kubernetes/namespace.yaml}")
        server.succeed("echo -n s3cret > /tmp/token")
        server.succeed("kubectl -n jetlag-system create secret generic jetlag-token --from-file=token=/tmp/token")
        server.succeed("kubectl apply -k ${../deploy/kubernetes}")
        server.succeed("kubectl -n jetlag-system rollout status ds/jetlag-agent --timeout=60s >&2")
        server.succeed("kubectl -n jetlag-system rollout status deploy/jetlag-gateway --timeout=60s >&2")
        server.succeed("kubectl -n shop rollout status deploy/api deploy/other --timeout=60s >&2")
        server.succeed("systemd-run --unit=forward --setenv=KUBECONFIG=/etc/rancher/k3s/k3s.yaml kubectl -n jetlag-system port-forward svc/jetlag 7420")
        server.wait_for_open_port(7420, "127.0.0.1")

    with subtest("the containers are confined the way a real runtime does it"):
        for machine in [server, agent]:
            pid = machine.succeed("pgrep -f 'product.js$' | head -1").strip()
            confined = machine.succeed(f"cat /proc/{pid}/attr/current /proc/$(pgrep -x jetlag | head -1)/attr/current")
            print(confined)
            assert confined.count("cri-containerd.apparmor.d (enforce)") == 2, confined
            machine.succeed(f"grep -q 'Seccomp:.*2' /proc/{pid}/status")

    with subtest("resolve finds the processes of both pods, on both nodes"):
        found = jetlag("resolve --target k8s:shop/app=api")["processes"]
        assert sorted(p["node"] for p in found) == ["agent", "agent", "server", "server"], found

    with subtest("a shift reaches every process of the pods, and no other pod"):
        expect("api", 0, 4)
        assert jetlag("shift --target k8s:shop/app=api --offset 30d")["ok"]
        expect("api", 30, 4)
        expect("other", 0, 4)
        assert jetlag("advance 2d --target k8s:shop/app=api")["ok"]
        expect("api", 32, 4)

    with subtest("a restarted container and a new pod are shifted too"):
        ip = pods("api")[0]["status"]["podIP"]
        server.fail(f"curl -sSf --max-time 5 http://{ip}:8080/crash")
        server.succeed("kubectl -n shop scale deploy/api --replicas=3")
        server.succeed("kubectl -n shop rollout status deploy/api --timeout=60s >&2")
        deadline = time.time() + 60
        while True:
            try:
                expect("api", 32, 6)
                break
            except Exception as error:
                if time.time() > deadline:
                    raise error
                time.sleep(1)

    with subtest("freeze, then reset, on both nodes"):
        assert jetlag("freeze --target k8s:shop/app=api")["ok"]
        before = offsets("api")
        assert jetlag("reset --target k8s:shop/app=api")["ok"]
        expect("api", 0, 6)
        time.sleep(5)
        expect("api", 0, 6)
        assert all(d == 32 for d in before.values()), before

    with subtest("the optional NetworkPolicy lets only the gateway reach the agents"):
        ip = server.succeed("kubectl -n jetlag-system get pod -l app.kubernetes.io/name=jetlag-agent --field-selector spec.nodeName=agent -o jsonpath='{.items[0].status.podIP}'")
        reach = f"kubectl -n shop exec deploy/other -- ${lib.getExe nodejs-slim_26} -e 'fetch(\"http://{ip}:7420/healthz\", {{ signal: AbortSignal.timeout(3000) }}).then(() => process.exit(0), () => process.exit(1))'"
        server.succeed(reach)
        server.succeed("kubectl apply -f ${../deploy/kubernetes/agent/networkpolicy.yaml}")
        server.wait_until_fails(reach, timeout=60)
        assert jetlag("resolve --target k8s:shop/app=api")["processes"]

    with subtest("an agent that is down is reported"):
        server.succeed("kubectl -n jetlag-system get pods -o wide >&2")
        agent.crash()
        out = server.execute("jetlag status --target k8s:shop/app=api --server http://127.0.0.1:7420 --token-file /tmp/token --json 2>&1", timeout=60)
        print(out)
        assert out[0] != 0 and "agent http" in out[1], out
  '';
}
