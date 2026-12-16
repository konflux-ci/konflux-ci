package has

import (
	"testing"

	pipeline "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestBuildPipelineRunIsTransient(t *testing.T) {
	tests := []struct {
		name     string
		reason   string
		message  string
		expected bool
	}{
		{
			name:     "CouldntGetTask is transient",
			reason:   "CouldntGetTask",
			expected: true,
		},
		{
			name:     "CouldntGetPipeline is transient",
			reason:   "CouldntGetPipeline",
			message:  "Error retrieving pipeline for pipelinerun: resolver failed",
			expected: true,
		},
		{
			name:     "TaskRunImagePullFailed is transient",
			reason:   "TaskRunImagePullFailed",
			expected: true,
		},
		{
			name:     "resolution timeout in message is transient",
			reason:   "Failed",
			message:  "resolution took longer than global timeout of 1m0s",
			expected: true,
		},
		{
			name:     "unexpected EOF in message is transient",
			reason:   "Failed",
			message:  "connection error: unexpected EOF",
			expected: true,
		},
		{
			name:     "TaskRunImagePullFailed in message is transient",
			reason:   "Failed",
			message:  "task failed: TaskRunImagePullFailed",
			expected: true,
		},
		{
			name:     "generic Failed reason is not transient",
			reason:   "Failed",
			message:  "task X failed with exit code 1",
			expected: false,
		},
		{
			name:     "empty reason is not transient",
			reason:   "",
			expected: false,
		},
		{
			name:     "Succeeded is not transient",
			reason:   "Succeeded",
			expected: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := buildPipelineRunIsTransient(tc.reason, tc.message)
			if got != tc.expected {
				t.Errorf("buildPipelineRunIsTransient(%q, %q) = %v, want %v",
					tc.reason, tc.message, got, tc.expected)
			}
		})
	}
}

func TestRetriggerComponentPipelineRunRejectsUnsupportedGitProvider(t *testing.T) {
	const provider = "unsupported-provider"

	pr := &pipeline.PipelineRun{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{
				"app.kubernetes.io/managed-by":              "pipelinesascode.tekton.dev",
				"pipelinesascode.tekton.dev/url-repository": "org/repo",
				"pipelinesascode.tekton.dev/event-type":     "pull_request",
				"appstudio.openshift.io/component":          "component",
			},
			Annotations: map[string]string{
				"pipelinesascode.tekton.dev/git-provider": provider,
			},
		},
	}

	_, err := (&Controller{}).RetriggerComponentPipelineRun(nil, pr)
	if err == nil {
		t.Fatal("expected unsupported git provider to be rejected")
	}

	const want = `cannot retrigger PipelineRun for unsupported git provider "unsupported-provider"`
	if err.Error() != want {
		t.Fatalf("unexpected error: got %q, want %q", err, want)
	}
}
