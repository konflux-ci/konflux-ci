// Package proxyaae talks to the hub multicluster-proxy-aae service for
// MultiKueue PipelineRuns whose TaskRuns live on a spoke (or to resolve
// hub-local admission).
package proxyaae

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	pipeline "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
)

// Client lists TaskRuns for a hub PipelineRun via proxy-aae and resolves
// the worker cluster name.
type Client struct {
	BaseURL     string
	BearerToken string
	HTTPClient  *http.Client
}

// NewClient returns a Client. InsecureSkipVerify is used because Kind installs
// a self-signed proxy-server-tls certificate.
func NewClient(baseURL, bearerToken string) *Client {
	return &Client{
		BaseURL:     strings.TrimRight(baseURL, "/"),
		BearerToken: bearerToken,
		HTTPClient: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // Kind self-signed proxy-server-tls
			},
		},
	}
}

// ResolveResult is the JSON body from GET .../pipelineruns/{name}/resolve.
// proxy-aae serializes resolver.WorkerCluster as name/state (multicluster-proxy-aae v0.1.1).
type ResolveResult struct {
	Name    string `json:"name"`
	State   string `json:"state"`
	Message string `json:"message"`
}

// WorkerClusterName returns the spoke (or worker) name from a resolve response.
func (r ResolveResult) WorkerClusterName() string {
	return r.Name
}

// ResolveWorkerCluster asks proxy-aae which worker admitted the PipelineRun.
// HTTP 409 means not admitted / hub-local (no MultiKueue worker).
func (c *Client) ResolveWorkerCluster(ctx context.Context, namespace, pipelineRunName string) (ResolveResult, int, error) {
	path := fmt.Sprintf("/api/v1/namespaces/%s/pipelineruns/%s/resolve", namespace, pipelineRunName)
	body, code, err := c.get(ctx, path)
	if err != nil {
		return ResolveResult{}, code, err
	}
	var out ResolveResult
	if len(body) > 0 {
		if err := json.Unmarshal(body, &out); err != nil {
			// Non-JSON bodies (plain text errors) are still useful via Message.
			out.Message = strings.TrimSpace(string(body))
		}
	}
	return out, code, nil
}

// ListTaskRuns returns TaskRuns for a PipelineRun via proxy-aae.
func (c *Client) ListTaskRuns(ctx context.Context, namespace, pipelineRunName string) (*pipeline.TaskRunList, int, error) {
	path := fmt.Sprintf("/api/v1/namespaces/%s/pipelineruns/%s/taskruns", namespace, pipelineRunName)
	body, code, err := c.get(ctx, path)
	if err != nil {
		return nil, code, err
	}
	if code < 200 || code >= 300 {
		return nil, code, fmt.Errorf("proxy-aae list TaskRuns: HTTP %d: %s", code, strings.TrimSpace(string(body)))
	}
	var list pipeline.TaskRunList
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, code, fmt.Errorf("decode TaskRunList: %w", err)
	}
	return &list, code, nil
}

// ResultsForPipelineTask returns status.results for the TaskRun matching
// pipelineTaskName (label tekton.dev/pipelineTask or name suffix).
func (c *Client) ResultsForPipelineTask(ctx context.Context, namespace, pipelineRunName, pipelineTaskName string) ([]pipeline.TaskRunResult, error) {
	list, _, err := c.ListTaskRuns(ctx, namespace, pipelineRunName)
	if err != nil {
		return nil, err
	}
	for i := range list.Items {
		tr := &list.Items[i]
		if tr.Labels["tekton.dev/pipelineTask"] == pipelineTaskName {
			return tr.Status.Results, nil
		}
	}
	for i := range list.Items {
		tr := &list.Items[i]
		if strings.HasSuffix(tr.Name, "-"+pipelineTaskName) {
			return tr.Status.Results, nil
		}
	}
	return nil, fmt.Errorf("proxy-aae: TaskRun for pipelineTask %q not found under PipelineRun %s/%s (%d TaskRuns)",
		pipelineTaskName, namespace, pipelineRunName, len(list.Items))
}

// SpokePipelineRunUID returns the spoke PipelineRun UID from a live TaskRun
// (label tekton.dev/pipelineRunUID or ownerReference). Empty if unavailable.
func SpokePipelineRunUID(list *pipeline.TaskRunList) string {
	if list == nil {
		return ""
	}
	for i := range list.Items {
		tr := &list.Items[i]
		if uid := tr.Labels["tekton.dev/pipelineRunUID"]; uid != "" {
			return uid
		}
		for _, o := range tr.OwnerReferences {
			if o.Kind == "PipelineRun" && o.UID != "" {
				return string(o.UID)
			}
		}
	}
	return ""
}

func (c *Client) get(ctx context.Context, path string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, 0, err
	}
	if c.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.BearerToken)
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}
