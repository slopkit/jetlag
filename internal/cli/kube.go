package cli

import (
	"context"
	"flag"
	"fmt"
	"net"
	"strings"

	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
	"gitlab.techtailors.net/slopkit/jetlag/internal/k8s"
	"gitlab.techtailors.net/slopkit/jetlag/internal/target"
)

// kubeFlags configure Kubernetes Targets for `jetlag serve`: as the node
// agent (a DaemonSet with hostPID) it resolves pods on its own node; as the
// gateway it fans requests out to the agents.
type kubeFlags struct {
	node       string
	api        string
	tokenFile  string
	gateway    bool
	agentsNS   string
	agentsSel  string
	agentsPort int
}

func (k *kubeFlags) bind(fs *flag.FlagSet, env Env) {
	fs.StringVar(&k.node, "node", env.Getenv("NODE_NAME"), "this node's name: k8s: Targets resolve pods scheduled here (env NODE_NAME, from the downward API)")
	fs.StringVar(&k.api, "kube-api", env.Getenv("JETLAG_KUBE_API"), "Kubernetes API URL for k8s: Targets (default: the in-cluster service account when in a pod; http://127.0.0.1:8001 works with kubectl proxy)")
	fs.StringVar(&k.tokenFile, "kube-token-file", "", "bearer token file for --kube-api")
	fs.BoolVar(&k.gateway, "gateway", env.Getenv("JETLAG_GATEWAY") == "1", "serve k8s: Targets for the whole cluster by sending each request to every node agent (env JETLAG_GATEWAY=1)")
	fs.StringVar(&k.agentsNS, "agents-namespace", env.Getenv("POD_NAMESPACE"), "gateway: namespace of the agent pods (env POD_NAMESPACE)")
	fs.StringVar(&k.agentsSel, "agents-selector", "app.kubernetes.io/name=jetlag-agent", "gateway: label selector of the agent pods")
	fs.IntVar(&k.agentsPort, "agents-port", 7420, "gateway: the agents' API port")
}

// lister returns the pod lister: the API given, the in-cluster one, or none.
func (k *kubeFlags) lister(env Env) (*k8s.Client, error) {
	switch {
	case k.api != "":
		return &k8s.Client{API: k.api, TokenFile: k.tokenFile}, nil
	case env.Getenv("KUBERNETES_SERVICE_HOST") != "":
		return k8s.InCluster()
	}
	return nil, nil
}

// attach lets svc resolve k8s: Targets when it can reach the Kubernetes API.
func (k *kubeFlags) attach(svc *control.Service, env Env) error {
	c, err := k.lister(env)
	if err != nil {
		return err
	}
	if c == nil {
		return nil
	}
	if k.node == "" {
		return usagef("--node (or NODE_NAME) is required for k8s: Targets: an agent resolves only the pods on its own node")
	}
	svc.Resolver = target.Resolver{Pods: c, Node: k.node}
	return nil
}

// newGateway builds the gateway over the agents found through the API.
func (k *kubeFlags) newGateway(env Env, token string) (*k8s.Gateway, error) {
	c, err := k.lister(env)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, usagef("--gateway needs the Kubernetes API: run in a pod, or pass --kube-api")
	}
	if k.agentsNS == "" {
		return nil, usagef("--gateway needs --agents-namespace (or POD_NAMESPACE)")
	}
	return &k8s.Gateway{
		Token: token,
		Agents: func(ctx context.Context) ([]string, error) {
			ips, err := c.AgentAddrs(ctx, k.agentsNS, k.agentsSel)
			if err != nil {
				return nil, err
			}
			urls := make([]string, len(ips))
			for i, ip := range ips {
				urls[i] = fmt.Sprintf("http://%s", net.JoinHostPort(strings.TrimSpace(ip), fmt.Sprint(k.agentsPort)))
			}
			return urls, nil
		},
	}, nil
}
