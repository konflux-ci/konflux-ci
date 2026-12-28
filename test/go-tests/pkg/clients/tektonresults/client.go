// Package tektonresults reads archived TaskRun status.results from the
// Tekton Results HTTP API (used when live TaskRuns are gone from the cluster).
package tektonresults

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	pipeline "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
)

const (
	// DefaultAPIPathPrefix is the Results REST path under the API service.
	DefaultAPIPathPrefix = "/apis/results.tekton.dev/v1alpha2"
	// maxRecordListPages caps Results pagination (avoids unbounded scans of results/-).
	maxRecordListPages = 50
)

// Client talks to tekton-results-api-service (HTTPS on Kind).
type Client struct {
	BaseURL     string
	BearerToken string
	HTTPClient  *http.Client
}

// NewClient returns a Client. InsecureSkipVerify covers Kind's self-signed
// tekton-results-tls certificate.
func NewClient(baseURL, bearerToken string) *Client {
	return &Client{
		BaseURL:     strings.TrimRight(baseURL, "/"),
		BearerToken: bearerToken,
		HTTPClient: &http.Client{
			Timeout: 60 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // Kind self-signed results TLS
			},
		},
	}
}

// recordList is a partial decode of the Results ListRecords response.
type recordList struct {
	Records       []record `json:"records"`
	NextPageToken string   `json:"nextPageToken"`
}

type record struct {
	Name string     `json:"name"`
	Data recordData `json:"data"`
}

type recordData struct {
	Type  string `json:"type"`
	Value string `json:"value"` // base64-encoded JSON of the stored object
}

// ResultsForPipelineTask loads TaskRun results from Results.
//
// resultUIDs are tried first as Result parents (hub PipelineRun UID and/or
// spoke PipelineRun UID). When none yield a matching TaskRun, records under
// parents/{ns}/results/- are scanned. Matches prefer the expected TaskRun
// name; label/suffix matches also require tekton.dev/pipelineRun ==
// pipelineRunName so a shared tenant namespace cannot return another build's
// TEST_OUTPUT.
//
// On Multicluster Kind, spoke archives use the *spoke* PipelineRun UID as the
// Result parent — the hub UID alone returns empty.
func (c *Client) ResultsForPipelineTask(ctx context.Context, namespace, pipelineRunName, pipelineTaskName string, expectedTaskRunName string, resultUIDs ...string) ([]pipeline.TaskRunResult, error) {
	seen := map[string]struct{}{}
	for _, uid := range resultUIDs {
		uid = strings.TrimSpace(uid)
		if uid == "" {
			continue
		}
		if _, ok := seen[uid]; ok {
			continue
		}
		seen[uid] = struct{}{}
		results, ok, err := c.findTaskRunResults(ctx, namespace, uid, pipelineRunName, pipelineTaskName, expectedTaskRunName)
		if err != nil {
			return nil, err
		}
		if ok {
			return results, nil
		}
	}

	// Fallback: scan all Result parents in the namespace (spoke PR UID unknown).
	results, ok, err := c.findTaskRunResults(ctx, namespace, "-", pipelineRunName, pipelineTaskName, expectedTaskRunName)
	if err != nil {
		return nil, err
	}
	if ok {
		return results, nil
	}
	return nil, fmt.Errorf("tekton-results: TaskRun for pipelineTask %q (name %q) not found under PipelineRun %s/%s",
		pipelineTaskName, expectedTaskRunName, namespace, pipelineRunName)
}

// findTaskRunResults lists records for one Result parent, following pagination,
// and returns on the first matching TaskRun.
func (c *Client) findTaskRunResults(ctx context.Context, namespace, resultUID, pipelineRunName, pipelineTaskName, expectedTaskRunName string) ([]pipeline.TaskRunResult, bool, error) {
	pageToken := ""
	for page := 0; page < maxRecordListPages; page++ {
		list, err := c.listRecordsPage(ctx, namespace, resultUID, pageToken)
		if err != nil {
			return nil, false, err
		}
		if results, ok := matchTaskRunResults(list.Records, pipelineRunName, pipelineTaskName, expectedTaskRunName); ok {
			return results, true, nil
		}
		if list.NextPageToken == "" {
			return nil, false, nil
		}
		pageToken = list.NextPageToken
	}
	return nil, false, fmt.Errorf("tekton-results: exceeded %d record pages under results/%s in %s", maxRecordListPages, resultUID, namespace)
}

func (c *Client) listRecordsPage(ctx context.Context, namespace, resultUID, pageToken string) (recordList, error) {
	path := fmt.Sprintf("%s/parents/%s/results/%s/records", DefaultAPIPathPrefix, url.PathEscape(namespace), url.PathEscape(resultUID))
	if pageToken != "" {
		path += "?page_token=" + url.QueryEscape(pageToken)
	}
	body, code, err := c.get(ctx, path)
	if err != nil {
		return recordList{}, err
	}
	if code == http.StatusNotFound {
		return recordList{}, nil
	}
	if code < 200 || code >= 300 {
		return recordList{}, fmt.Errorf("tekton-results list records: HTTP %d: %s", code, strings.TrimSpace(string(body)))
	}
	if len(strings.TrimSpace(string(body))) == 0 || string(body) == "{}" {
		return recordList{}, nil
	}
	var list recordList
	if err := json.Unmarshal(body, &list); err != nil {
		return recordList{}, fmt.Errorf("decode records: %w", err)
	}
	return list, nil
}

func matchTaskRunResults(recs []record, pipelineRunName, pipelineTaskName, expectedTaskRunName string) ([]pipeline.TaskRunResult, bool) {
	// Pass 1: exact TaskRun name (unique child of the PipelineRun).
	if expectedTaskRunName != "" {
		for _, rec := range recs {
			if rec.Data.Type != "" && rec.Data.Type != "tekton.dev/v1.TaskRun" {
				continue
			}
			tr, ok := decodeTaskRun(rec.Data.Value)
			if !ok {
				continue
			}
			if tr.Name == expectedTaskRunName {
				return tr.Status.Results, true
			}
		}
	}
	// Pass 2: pipelineTask label / name suffix, only for this PipelineRun.
	for _, rec := range recs {
		if rec.Data.Type != "" && rec.Data.Type != "tekton.dev/v1.TaskRun" {
			continue
		}
		tr, ok := decodeTaskRun(rec.Data.Value)
		if !ok {
			continue
		}
		if pipelineRunName != "" && tr.Labels["tekton.dev/pipelineRun"] != pipelineRunName {
			continue
		}
		if tr.Labels["tekton.dev/pipelineTask"] == pipelineTaskName {
			return tr.Status.Results, true
		}
		if expectedTaskRunName == "" && strings.HasSuffix(tr.Name, "-"+pipelineTaskName) {
			return tr.Status.Results, true
		}
	}
	return nil, false
}

func decodeTaskRun(b64 string) (*pipeline.TaskRun, bool) {
	if b64 == "" {
		return nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		// Some servers may return raw JSON.
		raw = []byte(b64)
	}
	tr := &pipeline.TaskRun{}
	if err := json.Unmarshal(raw, tr); err != nil {
		return nil, false
	}
	if tr.Name == "" && tr.Kind != "" && tr.Kind != "TaskRun" {
		return nil, false
	}
	return tr, true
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
