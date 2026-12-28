package constants

import "time"

type BuildPipelineType string

const (
	GITHUB_TOKEN_ENV                 string = "GITHUB_TOKEN"          // #nosec
	GITHUB_E2E_ORGANIZATION_ENV      string = "MY_GITHUB_ORG"         // #nosec
	GITHUB_E2E_REPO_ENV              string = "E2E_REPO"              // #nosec
	GITHUB_E2E_ITS_REPO_ENV          string = "E2E_ITS_REPO"          // #nosec
	GITHUB_E2E_REPO_REVISION_ENV     string = "E2E_REPO_REVISION"     // #nosec
	GITHUB_E2E_ITS_REPO_REVISION_ENV string = "E2E_ITS_REPO_REVISION" // #nosec
	DefaultGitHubE2EOrganization     string = "konflux-ci"
	QUAY_E2E_ORGANIZATION_ENV        string = "QUAY_E2E_ORGANIZATION" // #nosec

	// DefaultIntegrationSRepo is the public repo used by the IntegrationTestScenario git resolver.
	// If changed to a private repo, a secret must be created in the namespace and token/tokenKey
	// params added to the resolver — see Konflux docs on accessing private repos in ITS.
	DefaultIntegrationSRepo string = "testrepo"

	// renovate: datasource=git-refs depName=https://github.com/konflux-ci/testrepo
	DefaultIntegrationSRepoRevision string = "878eb2976b97946f577a8dbb0cc391d5370efbbb"

	// renovate: datasource=git-refs depName=https://github.com/konflux-ci/testrepo
	DefaultIntegrationSITSRepoRevision string = "7ab8dd0157209308324be243d98301d8be3ae295"

	TEKTON_CHAINS_NS string = "openshift-pipelines" // #nosec

	E2E_APPLICATIONS_NAMESPACE_ENV string = "E2E_APPLICATIONS_NAMESPACE"

	SKIP_PAC_TESTS_ENV = "SKIP_PAC_TESTS"

	// Custom pipeline bundle overrides
	CUSTOM_DOCKER_BUILD_PIPELINE_BUNDLE_ENV                       string = "CUSTOM_DOCKER_BUILD_PIPELINE_BUNDLE"
	CUSTOM_DOCKER_BUILD_OCI_TA_PIPELINE_BUNDLE_ENV                string = "CUSTOM_DOCKER_BUILD_OCI_TA_PIPELINE_BUNDLE"
	CUSTOM_DOCKER_BUILD_OCI_TA_MIN_PIPELINE_BUNDLE_ENV            string = "CUSTOM_DOCKER_BUILD_OCI_TA_MIN_PIPELINE_BUNDLE"
	CUSTOM_DOCKER_BUILD_OCI_MULTI_PLATFORM_TA_PIPELINE_BUNDLE_ENV string = "CUSTOM_DOCKER_BUILD_OCI_MULTI_PLATFORM_TA_PIPELINE_BUNDLE"
	CUSTOM_FBC_BUILDER_PIPELINE_BUNDLE_ENV                        string = "CUSTOM_FBC_BUILDER_PIPELINE_BUNDLE"

	TEST_ENVIRONMENT_ENV = "TEST_ENVIRONMENT"

	// Namespace labels
	ArgoCDLabelKey    string = "argocd.argoproj.io/managed-by"
	ArgoCDLabelValue  string = "gitops-service-argocd"
	TenantLabelKey    string = "konflux-ci.dev/type"
	TenantLabelValue  string = "tenant"
	WorkspaceLabelKey string = "appstudio.redhat.com/workspace_name"

	RegistryAuthSecretName = "redhat-appstudio-registry-pull-secret"
	ComponentSecretName    = "comp-secret"

	QuayRepositorySecretName      = "quay-repository"
	QuayRepositorySecretNamespace = "e2e-secrets"

	TektonTaskTestOutputName      = "TEST_OUTPUT"
	DefaultPipelineServiceAccount = "konflux-integration-runner"
	PaCPullRequestBranchPrefix    = "konflux-"

	PipelineRunPollingInterval = 20 * time.Second

	SamplePrivateRepoName = "test-private-repo"
	DefaultPaCGitHubAppID = "310332"

	CheckrunStatusCompleted = "completed"

	E2ETestFinalizerName = "e2e-test"

	DEFAULT_GITHUB_BUILD_ORG  = "redhat-appstudio"
	DEFAULT_GITHUB_BUILD_REPO = "build-definitions"

	// Build pipeline types
	DockerBuild                   BuildPipelineType = "docker-build"
	DockerBuildOciTA              BuildPipelineType = "docker-build-oci-ta"
	DockerBuildOciTAMin           BuildPipelineType = "docker-build-oci-ta-min"
	DockerBuildMultiPlatformOciTa BuildPipelineType = "docker-build-multi-platform-oci-ta"
	FbcBuilder                    BuildPipelineType = "fbc-builder"

	UpstreamTestEnvironment string = "upstream"

	// RBAC
	KonfluxAdminUserActionsClusterRoleName = "konflux-admin-user-actions"
	DefaultKonfluxAdminRoleBindingName     = "user2-konflux-admin"
	DefaultKonfluxCIUserName               = "user2@konflux.dev"
)

var (
	ComponentPaCRequestAnnotation              = map[string]string{"build.appstudio.openshift.io/request": "configure-pac"}
	ComponentTriggerSimpleBuildAnnotation      = map[string]string{"build.appstudio.openshift.io/request": "trigger-simple-build"}
	ImageControllerAnnotationRequestPublicRepo = map[string]string{"image.redhat.com/generate": `{"visibility": "public"}`}
	IntegrationTestScenarioDefaultLabels       = map[string]string{"test.appstudio.openshift.io/optional": "false"}
	GitLabProjectIdsMap                        = map[string]string{"hacbs-test-project-integration": "56586709", "devfile-sample-hello-world": "60038001", "build-nudge-parent": "62134305", "build-nudge-child": "62134341"}
)

func GetGitLabProjectId(repoName string) string {
	for name, id := range GitLabProjectIdsMap {
		if name == repoName {
			return id
		}
	}
	return ""
}
