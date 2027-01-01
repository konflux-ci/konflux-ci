package build

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/clients/proxyaae"
	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/constants"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/openshift/library-go/pkg/image/reference"
	pipeline "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	"k8s.io/apimachinery/pkg/types"
	oras "oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/content/file"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/retry"

	crclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// TaskRunResultsReader loads TaskRun status.results from Tekton Results (or
// another archive). Used as Multicluster fallback when proxy-aae has no live
// TaskRuns.
type TaskRunResultsReader interface {
	ResultsForPipelineTask(ctx context.Context, pr *pipeline.PipelineRun, pipelineTaskName string) ([]pipeline.TaskRunResult, error)
}

// ValidateOptions selects how TaskRun results are fetched.
//
// When ProxyAAE is nil (single-cluster), fetch uses a hub Kubernetes Get via
// ChildReferences. When ProxyAAE is set (Multicluster), fetch always tries
// proxy-aae first, then Results — including hub-local MultiKueue runs.
type ValidateOptions struct {
	ProxyAAE *proxyaae.Client
	Results  TaskRunResultsReader
}

// taskNames lists pipeline tasks whose Tekton results are validated for default (docker) builds.
// docker-build-oci-ta-min and related pipelines use tpa-scan instead of the former clair-scan task.
var taskNames = []string{"tpa-scan", "clamav-scan", "deprecated-base-image-check", "sast-crypto-scan", "validate-fbc"}

// tasksGatedBySkipChecks are pipeline tasks that run only when params.skip-checks is "false".
// When skip-checks is "true", Tekton skips them and they have no TaskRun in ChildReferences.
var tasksGatedBySkipChecks = map[string]bool{
	"tpa-scan":                    true,
	"clamav-scan":                 true,
	"deprecated-base-image-check": true,
	"sast-crypto-scan":            true,
}

type TestOutput struct {
	Result    string `json:"result"`
	Timestamp string `json:"timestamp"`
	Note      string `json:"note"`
	Namespace string `json:"namespace"`
	Successes int    `json:"successes"`
	Failures  int    `json:"failures"`
	Warnings  int    `json:"warnings"`
}

// scanVulnerabilitySummary matches the vulnerabilities object in SCAN_OUTPUT from
// task-tpa-scan (and legacy task-clair-scan) for JSON unmarshalling.
type scanVulnerabilitySummary struct {
	Vulnerabilities Vulnerabilities `json:"vulnerabilities"`
}

type attachedScanReports map[string]string

type Vulnerabilities struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
}

// isSkipChecksEnabled returns true if the PipelineRun has skip-checks set to "true".
// When true, the pipeline skips security/check tasks (tpa-scan, clamav-scan, deprecated-base-image-check).
// It checks spec.params first (runtime value), then status.pipelineSpec.params default.
func isSkipChecksEnabled(pr *pipeline.PipelineRun) bool {
	for _, p := range pr.Spec.Params {
		if p.Name == "skip-checks" {
			return strings.EqualFold(strings.TrimSpace(p.Value.StringVal), "true")
		}
	}
	if pr.Status.PipelineSpec != nil {
		for _, p := range pr.Status.PipelineSpec.Params {
			if p.Name == "skip-checks" {
				return strings.EqualFold(strings.TrimSpace(p.Default.StringVal), "true")
			}
		}
	}
	return false
}

func ValidateBuildPipelineTestResults(pipelineRun *pipeline.PipelineRun, c crclient.Client, isFBCBuild bool, opts ...ValidateOptions) error {
	var opt ValidateOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	var imageURL string
	for _, result := range pipelineRun.Status.Results {
		if result.Name == "IMAGE_URL" {
			imageURL = strings.TrimSpace(result.Value.StringVal)
			break
		}
	}
	if imageURL == "" {
		return fmt.Errorf("unable to find IMAGE_URL result from PipelineRun %s", pipelineRun.Name)
	}

	skipChecks := isSkipChecksEnabled(pipelineRun)
	for _, taskName := range taskNames {
		// The validate-fbc task is only required for FBC pipelines which we can infer by the component name
		if !isFBCBuild && taskName == "validate-fbc" {
			continue
		}
		if isFBCBuild && (taskName == "tpa-scan" || taskName == "clamav-scan" || taskName == "sast-crypto-scan") {
			continue
		}
		// When skip-checks is true, Tekton skips the check tasks; they have no TaskRun. Skip validating them.
		if skipChecks && tasksGatedBySkipChecks[taskName] {
			continue
		}
		results, err := fetchTaskRunResults(c, pipelineRun, taskName, opt)
		if err != nil {
			return err
		}

		resultsToValidate := []string{constants.TektonTaskTestOutputName}

		if err := validateTaskRunResult(imageURL, results, resultsToValidate, taskName); err != nil {
			return err
		}

	}
	return nil
}

func fetchTaskRunResults(c crclient.Client, pr *pipeline.PipelineRun, pipelineTaskName string, opt ValidateOptions) ([]pipeline.TaskRunResult, error) {
	if opt.ProxyAAE == nil {
		return fetchTaskRunResultsFromHub(c, pr, pipelineTaskName)
	}

	ctx := context.Background()
	results, err := opt.ProxyAAE.ResultsForPipelineTask(ctx, pr.Namespace, pr.Name, pipelineTaskName)
	if err == nil && len(results) > 0 {
		return results, nil
	}
	proxyErr := err

	if opt.Results == nil {
		if proxyErr != nil {
			return nil, fmt.Errorf("proxy-aae TaskRun results failed and no Results fallback configured: %w", proxyErr)
		}
		return nil, fmt.Errorf("proxy-aae returned empty results for pipelineTask %q on %s/%s and no Results fallback configured",
			pipelineTaskName, pr.Namespace, pr.Name)
	}

	results, err = opt.Results.ResultsForPipelineTask(ctx, pr, pipelineTaskName)
	if err != nil {
		if proxyErr != nil {
			return nil, fmt.Errorf("proxy-aae: %v; tekton-results: %w", proxyErr, err)
		}
		return nil, fmt.Errorf("tekton-results fallback: %w", err)
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("tekton-results returned empty results for pipelineTask %q on %s/%s",
			pipelineTaskName, pr.Namespace, pr.Name)
	}
	return results, nil
}

func fetchTaskRunResultsFromHub(c crclient.Client, pr *pipeline.PipelineRun, pipelineTaskName string) ([]pipeline.TaskRunResult, error) {
	for _, chr := range pr.Status.ChildReferences {
		if chr.PipelineTaskName != pipelineTaskName {
			continue
		}
		taskRun := &pipeline.TaskRun{}
		taskRunKey := types.NamespacedName{Namespace: pr.Namespace, Name: chr.Name}
		if err := c.Get(context.Background(), taskRunKey, taskRun); err != nil {
			return nil, err
		}
		return taskRun.Status.Results, nil
	}
	return nil, fmt.Errorf(
		"pipelineTaskName %q not found in PipelineRun %s/%s", pipelineTaskName, pr.GetName(), pr.GetNamespace())
}

// ChildTaskRunName returns the TaskRun name for pipelineTaskName from
// ChildReferences, or empty if absent.
func ChildTaskRunName(pr *pipeline.PipelineRun, pipelineTaskName string) string {
	for _, chr := range pr.Status.ChildReferences {
		if chr.PipelineTaskName == pipelineTaskName {
			return chr.Name
		}
	}
	return ""
}

func validateTaskRunResult(imageURL string, trResults []pipeline.TaskRunResult, expectedResultNames []string, taskName string) error {
	for _, rn := range expectedResultNames {
		found := false
		for _, r := range trResults {
			if rn == r.Name {
				found = true
				switch r.Name {
				case constants.TektonTaskTestOutputName:
					var testOutput = &TestOutput{}
					err := json.Unmarshal([]byte(r.Value.StringVal), &testOutput)
					if err != nil {
						return fmt.Errorf("cannot parse %q result: %+v", constants.TektonTaskTestOutputName, err)
					}
				case "SCAN_OUTPUT":
					var testOutput = &scanVulnerabilitySummary{}
					err := json.Unmarshal([]byte(r.Value.StringVal), &testOutput)
					if err != nil {
						return fmt.Errorf("cannot parse SCAN_OUTPUT result: %+v", err)
					}
				case "REPORTS":
					var reports = attachedScanReports{}
					err := json.Unmarshal([]byte(r.Value.StringVal), &reports)
					if err != nil {
						return fmt.Errorf("cannot parse REPORTS result: %w", err)
					}
					for _, reportDigest := range reports {
						reportRef := fmt.Sprintf("%s@%s", imageURL, reportDigest)

						imageDir, err := pullArtifacts(reportRef)
						if err != nil {
							return fmt.Errorf("cannot fetch report from ref %s: %w", reportRef, err)
						}

						var hasNonEmptyReport bool
						if err := filepath.Walk(imageDir, func(p string, info fs.FileInfo, err error) error {
							if err != nil {
								return err
							}
							if info.IsDir() {
								return nil
							}
							if info.Size() == 0 {
								return fmt.Errorf("report %s from %s is empty", p, reportRef)
							}
							hasNonEmptyReport = true
							return nil
						}); err != nil {
							return err
						}

						if !hasNonEmptyReport {
							return fmt.Errorf("no report files were found in %s", reportRef)
						}
					}
				}
			}
		}
		if !found {
			return fmt.Errorf("expected result name %q not found in Task %q result", rn, taskName)
		}
	}
	return nil
}

func pullArtifacts(imagePullSpec string) (string, error) {
	storePath, err := os.MkdirTemp("", "pulled-artifacts")
	if err != nil {
		return "", err
	}
	fs, err := file.New(storePath)
	if err != nil {
		return "", err
	}
	defer fs.Close()

	imageRef, err := reference.Parse(imagePullSpec)
	if err != nil {
		return "", fmt.Errorf("cannot parse %s: %w", imagePullSpec, err)
	}

	repo, err := remote.NewRepository(imagePullSpec)
	if err != nil {
		return "", fmt.Errorf("cannot get repository from %s: %w", imagePullSpec, err)
	}
	repo.Client = &auth.Client{
		Client: retry.DefaultClient,
		Cache:  auth.NewCache(),
		Credential: auth.StaticCredential(imageRef.Registry, auth.Credential{
			AccessToken: os.Getenv("QUAY_TOKEN"),
		}),
	}

	ctx := context.Background()
	srcRef := imageRef.ID
	if srcRef == "" {
		srcRef = imageRef.Tag
	}

	opts := oras.DefaultCopyOptions
	opts.FindSuccessors = func(ctx context.Context, fetcher content.Fetcher, node ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		if node.MediaType != ocispec.MediaTypeImageManifest {
			return nil, nil
		}
		raw, err := content.FetchAll(ctx, fetcher, node)
		if err != nil {
			return nil, err
		}
		var manifest ocispec.Manifest
		if err := json.Unmarshal(raw, &manifest); err != nil {
			return nil, err
		}
		return manifest.Layers, nil
	}

	if _, err := oras.Copy(ctx, repo, srcRef, fs, srcRef, opts); err != nil {
		return "", fmt.Errorf("copying %s: %w", imagePullSpec, err)
	}
	return storePath, nil
}
