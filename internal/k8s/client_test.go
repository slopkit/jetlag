package k8s

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const podsJSON = `{"items":[
 {"metadata":{"name":"api-1","namespace":"shop","uid":"u1"},"spec":{"nodeName":"n1"},
  "status":{"phase":"Running","podIP":"10.1.0.5","containerStatuses":[{"containerID":"containerd://aaaaaaaaaaaaaaaa"},{"containerID":""}]}},
 {"metadata":{"name":"api-2","namespace":"shop","uid":"u2"},"spec":{"nodeName":"n1"},"status":{"phase":"Pending"}}
]}`

func TestListPodsSendsTheSelectorAndTokenAndDecodes(t *testing.T) {
	var gotPath, gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.Query().Encode(), r.Header.Get("Authorization")
		_, _ = w.Write([]byte(podsJSON))
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("sa-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Client{API: srv.URL, TokenFile: tok}
	pods, err := c.ListPods(context.Background(), "shop", "app.kubernetes.io/name=api,tier in (web)", "n1")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/v1/namespaces/shop/pods" || gotAuth != "Bearer sa-token" {
		t.Errorf("path %q auth %q", gotPath, gotAuth)
	}
	if !strings.Contains(gotQuery, "fieldSelector=spec.nodeName%3Dn1") || !strings.Contains(gotQuery, "labelSelector=app.kubernetes.io%2Fname%3Dapi%2Ctier+in+%28web%29") {
		t.Errorf("query %q", gotQuery)
	}
	if len(pods) != 2 || pods[0].Name != "api-1" || pods[0].Node != "n1" || pods[0].Phase != "Running" ||
		len(pods[0].ContainerIDs) != 1 || pods[0].ContainerIDs[0] != "containerd://aaaaaaaaaaaaaaaa" || pods[1].Phase != "Pending" {
		t.Errorf("pods = %+v", pods)
	}
	ips, err := c.AgentAddrs(context.Background(), "shop", "app=agent")
	if err != nil || len(ips) != 1 || ips[0] != "10.1.0.5" {
		t.Errorf("AgentAddrs = %v, %v; want only the running pod's IP", ips, err)
	}
}

func TestListPodsReportsAPIErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"pods is forbidden"}`, http.StatusForbidden)
	}))
	defer srv.Close()
	_, err := (&Client{API: srv.URL}).ListPods(context.Background(), "shop", "a=b", "")
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("err = %v, want the 403 and its message", err)
	}
}
