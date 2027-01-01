package tektonresults

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pipeline "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func encodeTaskRun(tr pipeline.TaskRun) string {
	raw, _ := json.Marshal(tr)
	return base64.StdEncoding.EncodeToString(raw)
}

func TestResultsForPipelineTaskHubUIDMissSpokeUIDHit(t *testing.T) {
	spokeUID := "spoke-pr-uid"
	hubUID := "hub-pr-uid"
	tr := pipeline.TaskRun{
		TypeMeta: metav1.TypeMeta{Kind: "TaskRun", APIVersion: "tekton.dev/v1"},
		ObjectMeta: metav1.ObjectMeta{
			Name: "pr-tpa-scan",
			Labels: map[string]string{
				"tekton.dev/pipelineTask": "tpa-scan",
				"tekton.dev/pipelineRun":  "pr",
			},
		},
		Status: pipeline.TaskRunStatus{
			TaskRunStatusFields: pipeline.TaskRunStatusFields{
				Results: []pipeline.TaskRunResult{{Name: "TEST_OUTPUT", Value: *pipeline.NewStructuredValues(`{"result":"SUCCESS"}`)}},
			},
		},
	}
	b64 := encodeTaskRun(tr)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/results/"+hubUID+"/"):
			_, _ = w.Write([]byte(`{}`))
		case strings.Contains(r.URL.Path, "/results/"+spokeUID+"/"):
			_ = json.NewEncoder(w).Encode(recordList{Records: []record{{
				Name: "ns/results/" + spokeUID + "/records/1",
				Data: recordData{Type: "tekton.dev/v1.TaskRun", Value: b64},
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	c.HTTPClient = srv.Client()
	got, err := c.ResultsForPipelineTask(context.Background(), "ns", "pr", "tpa-scan", "pr-tpa-scan", hubUID, spokeUID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "TEST_OUTPUT" {
		t.Fatalf("got %+v", got)
	}
}

func TestResultsForPipelineTaskScanDashParent(t *testing.T) {
	tr := pipeline.TaskRun{
		ObjectMeta: metav1.ObjectMeta{
			Name: "build-clamav-scan",
			Labels: map[string]string{
				"tekton.dev/pipelineTask": "clamav-scan",
				"tekton.dev/pipelineRun":  "build",
			},
		},
		Status: pipeline.TaskRunStatus{
			TaskRunStatusFields: pipeline.TaskRunStatusFields{
				Results: []pipeline.TaskRunResult{{Name: "TEST_OUTPUT", Value: *pipeline.NewStructuredValues(`{"result":"SUCCESS"}`)}},
			},
		},
	}
	b64 := encodeTaskRun(tr)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/results/-/") {
			_ = json.NewEncoder(w).Encode(recordList{Records: []record{{
				Data: recordData{Type: "tekton.dev/v1.TaskRun", Value: b64},
			}}})
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	c.HTTPClient = srv.Client()
	got, err := c.ResultsForPipelineTask(context.Background(), "ns", "build", "clamav-scan", "build-clamav-scan", "missing-uid")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestResultsForPipelineTaskScanDashRejectsOtherPipelineRun(t *testing.T) {
	other := pipeline.TaskRun{
		ObjectMeta: metav1.ObjectMeta{
			Name: "other-tpa-scan",
			Labels: map[string]string{
				"tekton.dev/pipelineTask": "tpa-scan",
				"tekton.dev/pipelineRun":  "other-pr",
			},
		},
		Status: pipeline.TaskRunStatus{
			TaskRunStatusFields: pipeline.TaskRunStatusFields{
				Results: []pipeline.TaskRunResult{{Name: "TEST_OUTPUT", Value: *pipeline.NewStructuredValues(`{"result":"SUCCESS"}`)}},
			},
		},
	}
	want := pipeline.TaskRun{
		ObjectMeta: metav1.ObjectMeta{
			Name: "mine-tpa-scan",
			Labels: map[string]string{
				"tekton.dev/pipelineTask": "tpa-scan",
				"tekton.dev/pipelineRun":  "mine-pr",
			},
		},
		Status: pipeline.TaskRunStatus{
			TaskRunStatusFields: pipeline.TaskRunStatusFields{
				Results: []pipeline.TaskRunResult{{Name: "TEST_OUTPUT", Value: *pipeline.NewStructuredValues(`{"result":"FAILURE"}`)}},
			},
		},
	}

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/results/-/") {
			_ = json.NewEncoder(w).Encode(recordList{Records: []record{
				{Data: recordData{Type: "tekton.dev/v1.TaskRun", Value: encodeTaskRun(other)}},
				{Data: recordData{Type: "tekton.dev/v1.TaskRun", Value: encodeTaskRun(want)}},
			}})
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	c.HTTPClient = srv.Client()
	got, err := c.ResultsForPipelineTask(context.Background(), "ns", "mine-pr", "tpa-scan", "mine-tpa-scan", "missing-uid")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Value.StringVal != `{"result":"FAILURE"}` {
		t.Fatalf("expected mine-pr FAILURE output, got %+v", got)
	}
}

func TestResultsForPipelineTaskFindsRecordOnLaterPage(t *testing.T) {
	page1 := pipeline.TaskRun{
		ObjectMeta: metav1.ObjectMeta{
			Name: "build-other",
			Labels: map[string]string{
				"tekton.dev/pipelineTask": "other",
				"tekton.dev/pipelineRun":  "build",
			},
		},
	}
	page2 := pipeline.TaskRun{
		ObjectMeta: metav1.ObjectMeta{
			Name: "build-clamav-scan",
			Labels: map[string]string{
				"tekton.dev/pipelineTask": "clamav-scan",
				"tekton.dev/pipelineRun":  "build",
			},
		},
		Status: pipeline.TaskRunStatus{
			TaskRunStatusFields: pipeline.TaskRunStatusFields{
				Results: []pipeline.TaskRunResult{{Name: "TEST_OUTPUT", Value: *pipeline.NewStructuredValues(`{"result":"SUCCESS"}`)}},
			},
		},
	}

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/results/pr-uid/") {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		token := r.URL.Query().Get("page_token")
		switch token {
		case "":
			_ = json.NewEncoder(w).Encode(recordList{
				Records:       []record{{Data: recordData{Type: "tekton.dev/v1.TaskRun", Value: encodeTaskRun(page1)}}},
				NextPageToken: "page-2",
			})
		case "page-2":
			_ = json.NewEncoder(w).Encode(recordList{
				Records: []record{{Data: recordData{Type: "tekton.dev/v1.TaskRun", Value: encodeTaskRun(page2)}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	c.HTTPClient = srv.Client()
	got, err := c.ResultsForPipelineTask(context.Background(), "ns", "build", "clamav-scan", "build-clamav-scan", "pr-uid")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "TEST_OUTPUT" {
		t.Fatalf("got %+v", got)
	}
}

func TestResultsForPipelineTaskScanDashLabelOnlyOtherPRErrors(t *testing.T) {
	other := pipeline.TaskRun{
		ObjectMeta: metav1.ObjectMeta{
			Name: "other-tpa-scan",
			Labels: map[string]string{
				"tekton.dev/pipelineTask": "tpa-scan",
				"tekton.dev/pipelineRun":  "other-pr",
			},
		},
		Status: pipeline.TaskRunStatus{
			TaskRunStatusFields: pipeline.TaskRunStatusFields{
				Results: []pipeline.TaskRunResult{{Name: "TEST_OUTPUT", Value: *pipeline.NewStructuredValues(`{"result":"SUCCESS"}`)}},
			},
		},
	}

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/results/-/") {
			_ = json.NewEncoder(w).Encode(recordList{Records: []record{
				{Data: recordData{Type: "tekton.dev/v1.TaskRun", Value: encodeTaskRun(other)}},
			}})
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	c.HTTPClient = srv.Client()
	_, err := c.ResultsForPipelineTask(context.Background(), "ns", "mine-pr", "tpa-scan", "mine-tpa-scan", "missing-uid")
	if err == nil {
		t.Fatal("expected error when only another PipelineRun's TaskRun is present")
	}
}
