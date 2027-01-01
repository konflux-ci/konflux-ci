package conformance

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/clients/proxyaae"
	pipeline "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
)

func hubBuildPR() *pipeline.PipelineRun {
	return &pipeline.PipelineRun{ObjectMeta: metav1.ObjectMeta{
		Name:      "build",
		Namespace: "default-tenant",
		UID:       types.UID("hub-uid"),
	}}
}

func recordClusterQuery(dest *string) resultsQuery {
	return func(
		_ context.Context,
		cfg *rest.Config,
		clusterLabel string,
		_ *pipeline.PipelineRun,
		_ string,
		_ []string,
	) ([]pipeline.TaskRunResult, error) {
		*dest = clusterLabel + " " + cfg.Host
		return nil, nil
	}
}

func TestMulticlusterResultsQueriesSpokeWhenTaskRunsAreArchived(t *testing.T) {
	const spoke = "konflux-spoke-1"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/taskruns"):
			_, _ = w.Write([]byte(`{"apiVersion":"tekton.dev/v1","kind":"TaskRunList","items":[]}`))
		case strings.HasSuffix(r.URL.Path, "/resolve"):
			_, _ = w.Write([]byte(`{"name":"` + spoke + `","state":"Admitted"}`))
		default:
			t.Fatalf("path %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)

	proxy := proxyaae.NewClient(srv.URL, "token")
	proxy.HTTPClient = srv.Client()

	orig := loadSpokeRestConfig
	t.Cleanup(func() { loadSpokeRestConfig = orig })
	loadSpokeRestConfig = func(name string) (*rest.Config, error) {
		if name != spoke {
			t.Fatalf("spoke config requested for %q", name)
		}
		return &rest.Config{Host: "https://" + spoke}, nil
	}

	var queried string
	reader := &multiclusterResultsReader{
		proxy:  proxy,
		hubCfg: &rest.Config{Host: "https://hub"},
		query: func(
			_ context.Context,
			cfg *rest.Config,
			clusterLabel string,
			_ *pipeline.PipelineRun,
			_ string,
			_ []string,
		) ([]pipeline.TaskRunResult, error) {
			queried = clusterLabel + " " + cfg.Host
			return []pipeline.TaskRunResult{{Name: "TEST_OUTPUT"}}, nil
		},
	}
	pr := hubBuildPR()
	got, err := reader.ResultsForPipelineTask(context.Background(), pr, "tpa-scan")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || queried != spoke+" https://"+spoke {
		t.Fatalf("got %+v queried %q", got, queried)
	}
}

func TestMulticlusterResultsStaysOnHubWhenResolveDoesNotNameAWorker(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{
			name:   "legacy workerCluster field",
			status: http.StatusOK,
			body:   `{"workerCluster":"konflux-spoke-1","cluster":"konflux-spoke-1"}`,
		},
		{name: "not admitted", status: http.StatusConflict, body: `not admitted`},
		{
			name:   "admitted with empty name",
			status: http.StatusOK,
			body:   `{"name":"","state":"Admitted"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/taskruns"):
					_, _ = w.Write([]byte(`{"apiVersion":"tekton.dev/v1","kind":"TaskRunList","items":[]}`))
				case strings.HasSuffix(r.URL.Path, "/resolve"):
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				default:
					t.Fatalf("path %s", r.URL.Path)
				}
			}))
			t.Cleanup(srv.Close)

			proxy := proxyaae.NewClient(srv.URL, "token")
			proxy.HTTPClient = srv.Client()

			orig := loadSpokeRestConfig
			t.Cleanup(func() { loadSpokeRestConfig = orig })
			loadSpokeRestConfig = func(name string) (*rest.Config, error) {
				t.Fatalf("spoke config requested for %q", name)
				return nil, nil
			}

			var queried string
			reader := &multiclusterResultsReader{
				proxy:  proxy,
				hubCfg: &rest.Config{Host: "https://hub"},
				query:  recordClusterQuery(&queried),
			}
			pr := hubBuildPR()
			if _, err := reader.ResultsForPipelineTask(context.Background(), pr, "tpa-scan"); err != nil {
				t.Fatal(err)
			}
			if queried != "hub https://hub" {
				t.Fatalf("queried %q", queried)
			}
		})
	}
}

func TestMulticlusterResultsDoesNotQueryWhenSpokeContextIsMissing(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/taskruns"):
			_, _ = w.Write([]byte(`{"apiVersion":"tekton.dev/v1","kind":"TaskRunList","items":[]}`))
		case strings.HasSuffix(r.URL.Path, "/resolve"):
			_, _ = w.Write([]byte(`{"name":"konflux-spoke-1","state":"Admitted"}`))
		default:
			t.Fatalf("path %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)

	proxy := proxyaae.NewClient(srv.URL, "token")
	proxy.HTTPClient = srv.Client()

	orig := loadSpokeRestConfig
	t.Cleanup(func() { loadSpokeRestConfig = orig })
	loadSpokeRestConfig = func(string) (*rest.Config, error) {
		return restConfigForSpoke("konflux-spoke-1")
	}

	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "config")
	const otherContext = "" +
		"apiVersion: v1\nkind: Config\n" +
		"clusters:\n- name: hub\n  cluster: {server: https://hub.example}\n" +
		"users:\n- name: hub\n  user: {token: worker-token}\n" +
		"contexts:\n" +
		"- name: kind-konflux-hub\n  context: {cluster: hub, user: hub}\n" +
		"current-context: kind-konflux-hub\n"
	if err := os.WriteFile(kubeconfig, []byte(otherContext), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)

	reader := &multiclusterResultsReader{
		proxy:  proxy,
		hubCfg: &rest.Config{Host: "https://hub", BearerToken: "worker-token"},
		query: func(
			context.Context, *rest.Config, string, *pipeline.PipelineRun, string, []string,
		) ([]pipeline.TaskRunResult, error) {
			t.Fatal("Results queried without a spoke admin context")
			return nil, nil
		},
	}
	pr := hubBuildPR()
	_, err := reader.ResultsForPipelineTask(context.Background(), pr, "tpa-scan")
	if err == nil || !strings.Contains(err.Error(), "explicit kubeconfig context") {
		t.Fatalf("got %v", err)
	}
}

func TestEnsureResultsReaderTokenIgnoresExistingBearerToken(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cfg := &rest.Config{Host: "http://127.0.0.1:1", BearerToken: "worker-token", Timeout: time.Second}
	token, err := ensureResultsReaderToken(ctx, cfg)
	if err == nil || token != "" {
		t.Fatalf("token %q err %v", token, err)
	}
	if token == "worker-token" || strings.Contains(err.Error(), "worker-token") {
		t.Fatalf("bearer token treated as Results access: %q %v", token, err)
	}
}

func TestRestConfigForSpokeUsesMatchingContextOnly(t *testing.T) {
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "config")
	const body = "" +
		"apiVersion: v1\nkind: Config\n" +
		"clusters:\n" +
		"- name: hub\n  cluster: {server: https://hub.example}\n" +
		"- name: spoke\n  cluster: {server: https://spoke.example}\n" +
		"users:\n" +
		"- name: hub\n  user: {token: hub-token}\n" +
		"- name: spoke\n  user: {token: spoke-token}\n" +
		"contexts:\n" +
		"- name: kind-konflux-hub\n  context: {cluster: hub, user: hub}\n" +
		"- name: kind-konflux-spoke-1\n" +
		"  context: {cluster: spoke, user: spoke}\n" +
		"current-context: kind-konflux-hub\n"
	if err := os.WriteFile(kubeconfig, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)

	cfg, err := restConfigForSpoke("konflux-spoke-1")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "https://spoke.example" {
		t.Fatalf("host %q", cfg.Host)
	}
	_, err = restConfigForSpoke("konflux-spoke-2")
	if err == nil || !strings.Contains(err.Error(), "explicit kubeconfig context") {
		t.Fatalf("other spoke got %v", err)
	}
}

func TestRestConfigForSpokeRequiresExplicitContext(t *testing.T) {
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "config")
	const emptyConfig = "apiVersion: v1\nkind: Config\nclusters: []\ncontexts: []\nusers: []\n"
	if err := os.WriteFile(kubeconfig, []byte(emptyConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)

	_, err := restConfigForSpoke("konflux-spoke-1")
	if err == nil || !strings.Contains(err.Error(), "explicit kubeconfig context") {
		t.Fatalf("got %v", err)
	}
}
