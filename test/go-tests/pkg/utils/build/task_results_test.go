package build

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/clients/proxyaae"
	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/clients/tektonresults"
	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/constants"
	pipeline "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestFetchTaskRunResultsSingleClusterHubGet(t *testing.T) {
	const (
		ns       = "tenant"
		prName   = "build-pr"
		taskName = "tpa-scan"
		trName   = "build-pr-tpa-scan"
	)
	tr := &pipeline.TaskRun{
		ObjectMeta: metav1.ObjectMeta{Name: trName, Namespace: ns},
		Status: pipeline.TaskRunStatus{
			TaskRunStatusFields: pipeline.TaskRunStatusFields{
				Results: []pipeline.TaskRunResult{{
					Name:  constants.TektonTaskTestOutputName,
					Value: *pipeline.NewStructuredValues(`{"result":"SUCCESS","successes":1,"failures":0,"warnings":0}`),
				}},
			},
		},
	}
	pr := &pipeline.PipelineRun{
		ObjectMeta: metav1.ObjectMeta{Name: prName, Namespace: ns, UID: "hub-uid"},
		Status: pipeline.PipelineRunStatus{
			PipelineRunStatusFields: pipeline.PipelineRunStatusFields{
				ChildReferences: []pipeline.ChildStatusReference{{
					Name:             trName,
					PipelineTaskName: taskName,
				}},
			},
		},
	}
	scheme := runtime.NewScheme()
	_ = pipeline.AddToScheme(scheme)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tr).Build()

	got, err := fetchTaskRunResults(c, pr, taskName, ValidateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != constants.TektonTaskTestOutputName {
		t.Fatalf("got %+v", got)
	}
}

func TestFetchTaskRunResultsMultiKueueUsesProxy(t *testing.T) {
	const (
		ns       = "multikueue-smoke"
		prName   = "pr-mk"
		taskName = "clamav-scan"
		trName   = "pr-mk-clamav-scan"
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces/"+ns+"/pipelineruns/"+prName+"/taskruns" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(pipeline.TaskRunList{
			Items: []pipeline.TaskRun{{
				ObjectMeta: metav1.ObjectMeta{
					Name:      trName,
					Namespace: ns,
					Labels:    map[string]string{"tekton.dev/pipelineTask": taskName},
				},
				Status: pipeline.TaskRunStatus{
					TaskRunStatusFields: pipeline.TaskRunStatusFields{
						Results: []pipeline.TaskRunResult{{
							Name:  constants.TektonTaskTestOutputName,
							Value: *pipeline.NewStructuredValues(`{"result":"SUCCESS","successes":1,"failures":0,"warnings":0}`),
						}},
					},
				},
			}},
		})
	}))
	defer srv.Close()

	proxy := proxyaae.NewClient(srv.URL, "tok")
	proxy.HTTPClient = srv.Client()
	pr := &pipeline.PipelineRun{ObjectMeta: metav1.ObjectMeta{Name: prName, Namespace: ns}}

	got, err := fetchTaskRunResults(nil, pr, taskName, ValidateOptions{ProxyAAE: proxy})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestFetchTaskRunResultsMultiKueueFallsBackToResults(t *testing.T) {
	const (
		ns       = "tenant"
		prName   = "build-pr"
		taskName = "tpa-scan"
		trName   = "build-pr-tpa-scan"
		spokeUID = "spoke-uid"
	)
	trJSON, _ := json.Marshal(pipeline.TaskRun{
		ObjectMeta: metav1.ObjectMeta{Name: trName, Labels: map[string]string{"tekton.dev/pipelineTask": taskName}},
		Status: pipeline.TaskRunStatus{
			TaskRunStatusFields: pipeline.TaskRunStatusFields{
				Results: []pipeline.TaskRunResult{{
					Name:  constants.TektonTaskTestOutputName,
					Value: *pipeline.NewStructuredValues(`{"result":"SUCCESS","successes":1,"failures":0,"warnings":0}`),
				}},
			},
		},
	})
	b64 := base64.StdEncoding.EncodeToString(trJSON)

	proxySrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}))
	defer proxySrv.Close()

	resultsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/results/"+spokeUID+"/") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"records": []map[string]any{{
					"data": map[string]string{"type": "tekton.dev/v1.TaskRun", "value": b64},
				}},
			})
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer resultsSrv.Close()

	proxy := proxyaae.NewClient(proxySrv.URL, "tok")
	proxy.HTTPClient = proxySrv.Client()
	resClient := tektonresults.NewClient(resultsSrv.URL, "tok")
	resClient.HTTPClient = resultsSrv.Client()

	reader := &staticResultsReader{client: resClient, uids: []string{"hub-uid", spokeUID}}
	pr := &pipeline.PipelineRun{
		ObjectMeta: metav1.ObjectMeta{Name: prName, Namespace: ns, UID: "hub-uid"},
		Status: pipeline.PipelineRunStatus{
			PipelineRunStatusFields: pipeline.PipelineRunStatusFields{
				ChildReferences: []pipeline.ChildStatusReference{{Name: trName, PipelineTaskName: taskName}},
			},
		},
	}

	got, err := fetchTaskRunResults(nil, pr, taskName, ValidateOptions{ProxyAAE: proxy, Results: reader})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != constants.TektonTaskTestOutputName {
		t.Fatalf("got %+v", got)
	}
}

func TestFetchTaskRunResultsMultiKueueProxyMissNoResultsErrors(t *testing.T) {
	proxySrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}))
	defer proxySrv.Close()
	proxy := proxyaae.NewClient(proxySrv.URL, "tok")
	proxy.HTTPClient = proxySrv.Client()
	pr := &pipeline.PipelineRun{ObjectMeta: metav1.ObjectMeta{Name: "pr", Namespace: "ns"}}
	_, err := fetchTaskRunResults(nil, pr, "tpa-scan", ValidateOptions{ProxyAAE: proxy})
	if err == nil || !strings.Contains(err.Error(), "no Results fallback") {
		t.Fatalf("expected Results fallback error, got %v", err)
	}
}

type staticResultsReader struct {
	client *tektonresults.Client
	uids   []string
}

func (s *staticResultsReader) ResultsForPipelineTask(ctx context.Context, pr *pipeline.PipelineRun, pipelineTaskName string) ([]pipeline.TaskRunResult, error) {
	return s.client.ResultsForPipelineTask(ctx, pr.Namespace, pr.Name, pipelineTaskName, ChildTaskRunName(pr, pipelineTaskName), s.uids...)
}
