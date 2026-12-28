package config

import (
	"fmt"

	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/constants"
	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/utils"
)

var UpstreamAppSpecs = []ApplicationSpec{
	{
		Name:            "Test local instance of konflux-ci - docker-build-oci-ta-min pipeline",
		ApplicationName: "konflux-ci-upstream-docker-build-oci-ta-min",
		Skip:            false,
		ComponentSpec: ComponentSpec{
			Name:              "konflux-ci-upstream",
			GitSourceUrl:      fmt.Sprintf("https://github.com/%s/%s", utils.GetEnv(constants.GITHUB_E2E_ORGANIZATION_ENV, constants.DefaultGitHubE2EOrganization), utils.GetEnv(constants.GITHUB_E2E_REPO_ENV, constants.DefaultIntegrationSRepo)),
			GitSourceRevision: utils.GetEnv(constants.GITHUB_E2E_REPO_REVISION_ENV, constants.DefaultIntegrationSRepoRevision),
			DockerFilePath:    "Dockerfile",
			BuildPipelineType: constants.DockerBuildOciTAMin,
			IntegrationTestScenario: IntegrationTestScenarioSpec{
				GitURL:      fmt.Sprintf("https://github.com/%s/%s", utils.GetEnv(constants.GITHUB_E2E_ORGANIZATION_ENV, constants.DefaultGitHubE2EOrganization), utils.GetEnv(constants.GITHUB_E2E_ITS_REPO_ENV, constants.DefaultIntegrationSRepo)),
				GitRevision: utils.GetEnv(constants.GITHUB_E2E_ITS_REPO_REVISION_ENV, constants.DefaultIntegrationSITSRepoRevision),
				TestPath:    "integration-tests/testrepo-integration.yaml",
			},
		},
	},
}
