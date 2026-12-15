package tekton

import (
	pipeline "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
)

// GetBundleRef returns the bundle reference from a pipelineRef
func GetBundleRef(pipelineRef *pipeline.PipelineRef) string {
	_, bundleRef := GetPipelineNameAndBundleRef(pipelineRef)
	return bundleRef
}
