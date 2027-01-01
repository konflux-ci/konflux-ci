package proxyaae

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pipeline "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestResultsForPipelineTask(t *testing.T) {
	const (
		ns     = "tenant"
		prName = "build-pr"
		task   = "tpa-scan"
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces/"+ns+"/pipelineruns/"+prName+"/taskruns" {
			t.Fatalf("path %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(pipeline.TaskRunList{
			Items: []pipeline.TaskRun{{
				ObjectMeta: metav1.ObjectMeta{
					Name:   prName + "-" + task,
					Labels: map[string]string{"tekton.dev/pipelineTask": task, "tekton.dev/pipelineRunUID": "spoke-uid"},
				},
				Status: pipeline.TaskRunStatus{
					TaskRunStatusFields: pipeline.TaskRunStatusFields{
						Results: []pipeline.TaskRunResult{{Name: "TEST_OUTPUT", Value: *pipeline.NewStructuredValues(`{"result":"SUCCESS"}`)}},
					},
				},
			}},
		})
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "token")
	c.HTTPClient = srv.Client()
	got, err := c.ResultsForPipelineTask(context.Background(), ns, prName, task)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "TEST_OUTPUT" {
		t.Fatalf("got %+v", got)
	}
}

func TestResolveWorkerCluster(t *testing.T) {
	// Literal server JSON. Encoding ResolveResult would hide a field-name mismatch.
	const body = `{"name":"konflux-spoke-2","state":"Admitted"}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/resolve") {
			t.Fatalf("path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "token")
	c.HTTPClient = srv.Client()
	res, code, err := c.ResolveWorkerCluster(context.Background(), "ns", "pr")
	if err != nil {
		t.Fatal(err)
	}
	if code != 200 || res.WorkerClusterName() != "konflux-spoke-2" || res.State != "Admitted" {
		t.Fatalf("code=%d res=%+v", code, res)
	}
}

func TestResolveWorkerClusterNotAdmitted(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte("not admitted"))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "token")
	c.HTTPClient = srv.Client()
	res, code, err := c.ResolveWorkerCluster(context.Background(), "ns", "pr")
	if err != nil {
		t.Fatal(err)
	}
	if code != http.StatusConflict || res.WorkerClusterName() != "" || res.Message != "not admitted" {
		t.Fatalf("code=%d res=%+v", code, res)
	}
}

func TestResolveWorkerClusterRejectsNonJSON(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("plain text"))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "token")
	c.HTTPClient = srv.Client()
	res, code, err := c.ResolveWorkerCluster(context.Background(), "ns", "pr")
	if err != nil {
		t.Fatal(err)
	}
	if code != http.StatusOK || res.WorkerClusterName() != "" || res.Message != "plain text" {
		t.Fatalf("code=%d res=%+v", code, res)
	}
}

func TestResolveWorkerClusterIgnoresLegacyFieldNames(t *testing.T) {
	const body = `{"workerCluster":"konflux-spoke-2","cluster":"konflux-spoke-2"}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "token")
	c.HTTPClient = srv.Client()
	res, code, err := c.ResolveWorkerCluster(context.Background(), "ns", "pr")
	if err != nil {
		t.Fatal(err)
	}
	if code != 200 || res.WorkerClusterName() != "" {
		t.Fatalf("legacy fields must not select a worker, code=%d res=%+v", code, res)
	}
}

func TestSpokePipelineRunUID(t *testing.T) {
	list := &pipeline.TaskRunList{Items: []pipeline.TaskRun{{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"tekton.dev/pipelineRunUID": "abc"}},
	}}}
	if got := SpokePipelineRunUID(list); got != "abc" {
		t.Fatalf("got %q", got)
	}
}
