package tekton

import (
	pipeline "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
)

func NewBundleResolverPipelineRef(name string, bundleRef string) *pipeline.PipelineRef {
	return &pipeline.PipelineRef{
		ResolverRef: pipeline.ResolverRef{
			Resolver: "bundles",
			Params: []pipeline.Param{
				{Name: "name", Value: pipeline.ParamValue{StringVal: name, Type: pipeline.ParamTypeString}},
				{Name: "bundle", Value: pipeline.ParamValue{StringVal: bundleRef, Type: pipeline.ParamTypeString}},
				{Name: "kind", Value: pipeline.ParamValue{StringVal: "pipeline", Type: pipeline.ParamTypeString}},
			},
		},
	}
}
