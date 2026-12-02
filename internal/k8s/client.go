// Package k8s is Jetlag's Kubernetes side: a small client for the pod lists
// that `k8s:` Targets need, and the gateway that fans a request out to the node
// agents. It talks to the API server over plain REST so Jetlag carries no
// client library.
package k8s

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/target"
)

// Paths of the service account Kubernetes mounts into every pod.
const (
	serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"
	tokenFile         = serviceAccountDir + "/token"
	caFile            = serviceAccountDir + "/ca.crt"
)

// Client reads pods from the Kubernetes API.
type Client struct {
	// API is the server URL, such as https://10.43.0.1:443 or, with
	// `kubectl proxy`, http://127.0.0.1:8001.
	API string
	// TokenFile holds the bearer token. It is read on every request, because
	// projected service account tokens are rotated. Empty means no token.
	TokenFile string
	// HTTP overrides the HTTP client (tests).
	HTTP *http.Client
}

var _ target.PodLister = (*Client)(nil)

// InCluster returns a Client for the service account of the pod it runs in.
func InCluster() (*Client, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("not running in a Kubernetes pod (KUBERNETES_SERVICE_HOST is not set)")
	}
	ca, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("service account CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("service account CA: no certificate found")
	}
	if strings.Contains(host, ":") { // IPv6
		host = "[" + host + "]"
	}
	return &Client{
		API:       "https://" + host + ":" + port,
		TokenFile: tokenFile,
		HTTP: &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		}},
	}, nil
}

type podList struct {
	Items []struct {
		Metadata struct {
			Name              string `json:"name"`
			Namespace         string `json:"namespace"`
			UID               string `json:"uid"`
			DeletionTimestamp string `json:"deletionTimestamp"`
		} `json:"metadata"`
		Spec struct {
			NodeName string `json:"nodeName"`
		} `json:"spec"`
		Status struct {
			Phase             string `json:"phase"`
			PodIP             string `json:"podIP"`
			ContainerStatuses []struct {
				ContainerID string `json:"containerID"`
			} `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

// ListPods implements target.PodLister.
func (c *Client) ListPods(ctx context.Context, namespace, selector, node string) ([]target.Pod, error) {
	list, err := c.pods(ctx, namespace, selector, node)
	if err != nil {
		return nil, err
	}
	var pods []target.Pod
	for _, it := range list.Items {
		p := target.Pod{
			Namespace: it.Metadata.Namespace, Name: it.Metadata.Name, UID: it.Metadata.UID,
			Node: it.Spec.NodeName, Phase: it.Status.Phase,
		}
		for _, cs := range it.Status.ContainerStatuses {
			if cs.ContainerID != "" {
				p.ContainerIDs = append(p.ContainerIDs, cs.ContainerID)
			}
		}
		pods = append(pods, p)
	}
	return pods, nil
}

// AgentAddrs returns the IP of every running pod that matches the selector,
// which is how the gateway finds the node agents.
func (c *Client) AgentAddrs(ctx context.Context, namespace, selector string) ([]string, error) {
	list, err := c.pods(ctx, namespace, selector, "")
	if err != nil {
		return nil, err
	}
	var ips []string
	for _, it := range list.Items {
		if it.Status.Phase == "Running" && it.Status.PodIP != "" {
			ips = append(ips, it.Status.PodIP)
		}
	}
	return ips, nil
}

func (c *Client) pods(ctx context.Context, namespace, selector, node string) (*podList, error) {
	q := url.Values{}
	q.Set("labelSelector", selector)
	if node != "" {
		q.Set("fieldSelector", "spec.nodeName="+node)
	}
	u := strings.TrimRight(c.API, "/") + "/api/v1/namespaces/" + url.PathEscape(namespace) + "/pods?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if c.TokenFile != "" {
		tok, err := os.ReadFile(c.TokenFile)
		if err != nil {
			return nil, fmt.Errorf("Kubernetes token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Kubernetes API: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, fmt.Errorf("Kubernetes API: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Kubernetes API: %s: %s", resp.Status, strings.TrimSpace(string(body[:min(len(body), 300)])))
	}
	var list podList
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("Kubernetes API: bad pod list: %w", err)
	}
	return &list, nil
}
