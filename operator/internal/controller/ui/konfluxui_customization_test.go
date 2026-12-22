/*
Copyright 2025 Konflux CI.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package ui

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/testutil"
	"github.com/konflux-ci/konflux-ci/operator/pkg/clusterinfo"
	"github.com/konflux-ci/konflux-ci/operator/pkg/contenthash"
	"github.com/konflux-ci/konflux-ci/operator/pkg/customization"
	"github.com/konflux-ci/konflux-ci/operator/pkg/dex"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/oauth2proxy"
)

// testEndpoint is the default test endpoint URL.
var testEndpoint = &url.URL{Scheme: "https", Host: "localhost:9443"}

// getUIDeployment returns a deep copy of a UI deployment from the manifests.
func getUIDeployment(t *testing.T, name string) *appsv1.Deployment {
	t.Helper()
	store := testutil.GetTestObjectStore(t)
	objects, err := store.GetForComponent(manifests.UI)
	if err != nil {
		t.Fatalf("failed to get UI manifests: %v", err)
	}

	for _, obj := range objects {
		if deployment, ok := obj.(*appsv1.Deployment); ok {
			if deployment.Name == name {
				return deployment
			}
		}
	}
	t.Fatalf("deployment %q not found in UI manifests", name)
	return nil
}

// requiredOAuth2ProxyEnvVars are the environment variables that must be set for oauth2-proxy.
var requiredOAuth2ProxyEnvVars = []string{
	"OAUTH2_PROXY_PROVIDER",
	"OAUTH2_PROXY_REDIRECT_URL",
	"OAUTH2_PROXY_OIDC_ISSUER_URL",
	"OAUTH2_PROXY_LOGIN_URL",
	"OAUTH2_PROXY_SKIP_OIDC_DISCOVERY",
	"OAUTH2_PROXY_REDEEM_URL",
	"OAUTH2_PROXY_OIDC_JWKS_URL",
	"OAUTH2_PROXY_COOKIE_SECURE",
	"OAUTH2_PROXY_COOKIE_NAME",
	"OAUTH2_PROXY_COOKIE_SAMESITE",
	"OAUTH2_PROXY_COOKIE_CSRF_SAMESITE",
	"OAUTH2_PROXY_EMAIL_DOMAINS",
	"OAUTH2_PROXY_SET_XAUTHREQUEST",
	"OAUTH2_PROXY_SKIP_JWT_BEARER_TOKENS",
	"OAUTH2_PROXY_BEARER_TOKEN_LOGIN_FALLBACK",
	"OAUTH2_PROXY_OIDC_EXTRA_AUDIENCES",
	"OAUTH2_PROXY_PROVIDER_CA_FILES",
	"OAUTH2_PROXY_WHITELIST_DOMAINS",
}

// assertOAuth2ProxyEnvVarsSet verifies that all required oauth2-proxy env vars are present.
func assertOAuth2ProxyEnvVarsSet(g *gomega.WithT, container *corev1.Container) {
	envMap := make(map[string]string)
	for _, env := range container.Env {
		envMap[env.Name] = env.Value
	}
	for _, key := range requiredOAuth2ProxyEnvVars {
		g.Expect(envMap).To(gomega.HaveKey(key), "missing required env var: %s", key)
	}
}

// assertNoConflictingEnvVars verifies no env var has both value and valueFrom set.
func assertNoConflictingEnvVars(g *gomega.WithT, container *corev1.Container) {
	for _, env := range container.Env {
		hasValue := env.Value != ""
		hasValueFrom := env.ValueFrom != nil
		g.Expect(hasValue && hasValueFrom).To(gomega.BeFalse(),
			"env var %s has both value (%q) and valueFrom set - this is invalid", env.Name, env.Value)
	}
}

func TestBuildProxyOverlay(t *testing.T) {
	t.Run("nil spec returns overlay with oauth2-proxy config", func(t *testing.T) {
		g := gomega.NewWithT(t)
		overlay, err := buildProxyOverlay(nil, nil, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(overlay).NotTo(gomega.BeNil())

		deployment := getUIDeployment(t, proxyDeploymentName)
		err = overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, oauth2ProxyContainerName)
		g.Expect(container).NotTo(gomega.BeNil())
		assertNoConflictingEnvVars(g, container)
		assertOAuth2ProxyEnvVarsSet(g, container)
	})

	t.Run("empty spec returns overlay with oauth2-proxy config", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.ProxyDeploymentSpec{}
		overlay, err := buildProxyOverlay(spec, nil, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(overlay).NotTo(gomega.BeNil())

		deployment := getUIDeployment(t, proxyDeploymentName)
		err = overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, oauth2ProxyContainerName)
		g.Expect(container).NotTo(gomega.BeNil())
		assertNoConflictingEnvVars(g, container)
		assertOAuth2ProxyEnvVarsSet(g, container)
	})

	t.Run("adds CA bundle volume and mount", func(t *testing.T) {
		g := gomega.NewWithT(t)
		overlay, err := buildProxyOverlay(nil, nil, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(overlay).NotTo(gomega.BeNil())

		deployment := getUIDeployment(t, proxyDeploymentName)
		err = overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// Verify CA bundle volume exists (Projected volume for rotation support)
		caVolume := kubernetes.FindVolume(deployment.Spec.Template.Spec.Volumes, oauth2proxy.CABundleVolumeName)
		g.Expect(caVolume).NotTo(gomega.BeNil(), "ca-bundle volume should exist")
		g.Expect(caVolume.Projected).NotTo(gomega.BeNil(), "ca-bundle volume should be a Projected volume")
		g.Expect(caVolume.Projected.Sources).To(gomega.HaveLen(1))
		g.Expect(caVolume.Projected.Sources[0].Secret).NotTo(gomega.BeNil())
		g.Expect(caVolume.Projected.Sources[0].Secret.Name).To(gomega.Equal(oauth2proxy.CABundleSecretName))
		g.Expect(caVolume.Projected.Sources[0].Secret.Items).To(gomega.HaveLen(1))
		g.Expect(caVolume.Projected.Sources[0].Secret.Items[0].Key).To(gomega.Equal(oauth2proxy.CABundleSecretKey))
		g.Expect(caVolume.Projected.Sources[0].Secret.Items[0].Path).To(gomega.Equal(oauth2proxy.CABundleFilename))

		// Verify CA bundle mount in oauth2-proxy container
		container := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, oauth2ProxyContainerName)
		g.Expect(container).NotTo(gomega.BeNil())

		caMount := kubernetes.FindVolumeMount(container.VolumeMounts, oauth2proxy.CABundleVolumeName)
		g.Expect(caMount).NotTo(gomega.BeNil(), "ca-bundle mount should exist")
		g.Expect(caMount.MountPath).To(gomega.Equal(oauth2proxy.CABundleMountDir))
		g.Expect(caMount.SubPath).To(gomega.Equal(""), "subPath should be empty to enable automatic rotation")
		g.Expect(caMount.ReadOnly).To(gomega.BeTrue())
	})

	t.Run("reverse proxy resources are applied", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.ProxyDeploymentSpec{
			ReverseProxy: &konfluxv1alpha1.ContainerSpec{
				Resources: &corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("500m"),
						corev1.ResourceMemory: resource.MustParse("256Mi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("100m"),
						corev1.ResourceMemory: resource.MustParse("128Mi"),
					},
				},
			},
		}

		deployment := getUIDeployment(t, proxyDeploymentName)
		overlay, err := buildProxyOverlay(spec, nil, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		err = overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		rpContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil())
		g.Expect(rpContainer.Resources.Limits.Cpu().String()).To(gomega.Equal("500m"))
		g.Expect(rpContainer.Resources.Limits.Memory().String()).To(gomega.Equal("256Mi"))
		g.Expect(rpContainer.Resources.Requests.Cpu().String()).To(gomega.Equal("100m"))
		g.Expect(rpContainer.Resources.Requests.Memory().String()).To(gomega.Equal("128Mi"))
	})

	t.Run("oauth2-proxy resources are applied", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.ProxyDeploymentSpec{
			OAuth2Proxy: &konfluxv1alpha1.ContainerSpec{
				Resources: &corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("200m"),
						corev1.ResourceMemory: resource.MustParse("128Mi"),
					},
				},
			},
		}

		deployment := getUIDeployment(t, proxyDeploymentName)
		overlay, err := buildProxyOverlay(spec, nil, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		err = overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, oauth2ProxyContainerName)
		g.Expect(container).NotTo(gomega.BeNil())
		g.Expect(container.Resources.Limits.Cpu().String()).To(gomega.Equal("200m"))
		g.Expect(container.Resources.Limits.Memory().String()).To(gomega.Equal("128Mi"))

		// Verify required env vars are set
		assertOAuth2ProxyEnvVarsSet(g, container)
	})

	t.Run("both containers can be customized", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.ProxyDeploymentSpec{
			ReverseProxy: &konfluxv1alpha1.ContainerSpec{
				Resources: &corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU: resource.MustParse("1"),
					},
				},
			},
			OAuth2Proxy: &konfluxv1alpha1.ContainerSpec{
				Resources: &corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU: resource.MustParse("500m"),
					},
				},
			},
		}

		deployment := getUIDeployment(t, proxyDeploymentName)
		overlay, err := buildProxyOverlay(spec, nil, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		err = overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		rpContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil())
		g.Expect(rpContainer.Resources.Limits.Cpu().String()).To(gomega.Equal("1"))

		oauth2Container := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, oauth2ProxyContainerName)
		g.Expect(oauth2Container).NotTo(gomega.BeNil())
		g.Expect(oauth2Container.Resources.Limits.Cpu().String()).To(gomega.Equal("500m"))

		// Verify required env vars are set
		assertOAuth2ProxyEnvVarsSet(g, oauth2Container)
	})

	t.Run("preserves existing container fields", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.ProxyDeploymentSpec{
			ReverseProxy: &konfluxv1alpha1.ContainerSpec{
				Resources: &corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU: resource.MustParse("500m"),
					},
				},
			},
		}

		deployment := getUIDeployment(t, proxyDeploymentName)
		rpContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil(), "reverse-proxy container must exist in proxy deployment")
		originalImage := rpContainer.Image

		overlay, err := buildProxyOverlay(spec, nil, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		err = overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		rpContainer = kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil())
		g.Expect(rpContainer.Image).To(gomega.Equal(originalImage))
	})

	t.Run("invalid proxy hostnames are rejected", func(t *testing.T) {
		g := gomega.NewWithT(t)
		oauth := buildOAuth2ProxyOptions(testEndpoint, false, nil)
		cases := []*konfluxv1alpha1.ProxyDeploymentSpec{
			{TektonResults: &konfluxv1alpha1.TektonResultsSpec{Hostname: "results.example/extra"}},
			{Endpoints: &konfluxv1alpha1.ProxyEndpointsSpec{
				Kite: &konfluxv1alpha1.KiteEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: true, Hostname: "kite.example com"}},
			}},
			{Endpoints: &konfluxv1alpha1.ProxyEndpointsSpec{
				KubeArchive: &konfluxv1alpha1.KubeArchiveEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: true, Hostname: "archive.example/extra"}},
			}},
			{Endpoints: &konfluxv1alpha1.ProxyEndpointsSpec{
				Watson: &konfluxv1alpha1.WatsonEndpointSpec{Enabled: true, Hostname: "watson.example\"x", SecretName: "watson-secret"},
			}},
		}
		for _, spec := range cases {
			_, err := buildProxyOverlay(spec, nil, "", "", false, oauth...)
			g.Expect(err).To(gomega.HaveOccurred())
		}
	})

	t.Run("absolute tektonResults hostname with a trailing dot is accepted", func(t *testing.T) {
		g := gomega.NewWithT(t)
		const hostname = "results.example.svc.cluster.local."
		spec := &konfluxv1alpha1.ProxyDeploymentSpec{
			TektonResults: &konfluxv1alpha1.TektonResultsSpec{Hostname: hostname},
		}

		deployment := getUIDeployment(t, proxyDeploymentName)
		overlay, err := buildProxyOverlay(spec, nil, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(overlay.ApplyToDeployment(deployment)).To(gomega.Succeed())

		initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
		g.Expect(initContainer).NotTo(gomega.BeNil())
		g.Expect(envToMap(initContainer.Env)).To(gomega.HaveKeyWithValue("TEKTON_RESULTS_HOSTNAME", hostname))
	})
}

func TestBuildOAuth2ProxyOptions(t *testing.T) {
	t.Run("returns default options for empty spec", func(t *testing.T) {
		g := gomega.NewWithT(t)

		opts := buildOAuth2ProxyOptions(testEndpoint, false, nil)

		// Apply options to a container to verify
		c := &corev1.Container{}
		for _, opt := range opts {
			opt(c, customization.DeploymentContext{})
		}

		envMap := make(map[string]string)
		for _, env := range c.Env {
			envMap[env.Name] = env.Value
		}

		// Verify default hostname/port are used
		g.Expect(envMap["OAUTH2_PROXY_REDIRECT_URL"]).To(gomega.Equal("https://localhost:9443/oauth2/callback"))
		g.Expect(envMap["OAUTH2_PROXY_WHITELIST_DOMAINS"]).To(gomega.Equal("localhost:9443"))
	})

	t.Run("returns all required options", func(t *testing.T) {
		g := gomega.NewWithT(t)

		opts := buildOAuth2ProxyOptions(testEndpoint, false, nil)

		// Apply options to a container
		c := &corev1.Container{}
		for _, opt := range opts {
			opt(c, customization.DeploymentContext{})
		}

		envMap := make(map[string]string)
		for _, env := range c.Env {
			envMap[env.Name] = env.Value
		}

		// Verify all required env vars are present
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_PROVIDER"))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_REDIRECT_URL"))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_OIDC_ISSUER_URL"))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_LOGIN_URL"))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_SKIP_OIDC_DISCOVERY"))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_REDEEM_URL"))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_OIDC_JWKS_URL"))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_COOKIE_SECURE"))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_COOKIE_NAME"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("OAUTH2_PROXY_COOKIE_SAMESITE", "strict"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("OAUTH2_PROXY_COOKIE_CSRF_SAMESITE", "lax"))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_EMAIL_DOMAINS"))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_SET_XAUTHREQUEST"))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_SKIP_JWT_BEARER_TOKENS"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("OAUTH2_PROXY_BEARER_TOKEN_LOGIN_FALLBACK", "false"))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_OIDC_EXTRA_AUDIENCES"))
		g.Expect(envMap["OAUTH2_PROXY_OIDC_EXTRA_AUDIENCES"]).To(gomega.Equal(dex.CLIClientID))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_PROVIDER_CA_FILES"))
		g.Expect(envMap["OAUTH2_PROXY_PROVIDER_CA_FILES"]).To(gomega.Equal(oauth2proxy.CABundleMountPath))
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_WHITELIST_DOMAINS"))
	})

	t.Run("includes allow unverified email when OpenShift login enabled", func(t *testing.T) {
		g := gomega.NewWithT(t)

		opts := buildOAuth2ProxyOptions(testEndpoint, true, nil)

		// Apply options to a container
		c := &corev1.Container{}
		for _, opt := range opts {
			opt(c, customization.DeploymentContext{})
		}

		envMap := make(map[string]string)
		for _, env := range c.Env {
			envMap[env.Name] = env.Value
		}

		// Verify allow unverified email is set
		g.Expect(envMap).To(gomega.HaveKey("OAUTH2_PROXY_INSECURE_OIDC_ALLOW_UNVERIFIED_EMAIL"))
		g.Expect(envMap["OAUTH2_PROXY_INSECURE_OIDC_ALLOW_UNVERIFIED_EMAIL"]).To(gomega.Equal("true"))
	})

	t.Run("does not include allow unverified email when OpenShift login disabled", func(t *testing.T) {
		g := gomega.NewWithT(t)

		opts := buildOAuth2ProxyOptions(testEndpoint, false, nil)

		// Apply options to a container
		c := &corev1.Container{}
		for _, opt := range opts {
			opt(c, customization.DeploymentContext{})
		}

		envMap := make(map[string]string)
		for _, env := range c.Env {
			envMap[env.Name] = env.Value
		}

		// Verify allow unverified email is NOT set
		g.Expect(envMap).NotTo(gomega.HaveKey("OAUTH2_PROXY_INSECURE_OIDC_ALLOW_UNVERIFIED_EMAIL"))
	})

	t.Run("uses relative redirect and multi-host whitelist when additional FQDNs are set", func(t *testing.T) {
		g := gomega.NewWithT(t)

		primary := &url.URL{Scheme: "https", Host: "primary.example.com"}
		opts := buildOAuth2ProxyOptions(primary, false, []string{
			"alias-a.example.com",
			"alias-b.example.com",
		})

		c := &corev1.Container{}
		for _, opt := range opts {
			opt(c, customization.DeploymentContext{})
		}

		envMap := make(map[string]string)
		for _, env := range c.Env {
			envMap[env.Name] = env.Value
		}

		g.Expect(envMap["OAUTH2_PROXY_REDIRECT_URL"]).To(gomega.Equal("/oauth2/callback"))
		g.Expect(envMap["OAUTH2_PROXY_REVERSE_PROXY"]).To(gomega.Equal("true"))
		g.Expect(envMap["OAUTH2_PROXY_OIDC_ISSUER_URL"]).To(gomega.Equal("https://primary.example.com/idp/"))
		g.Expect(envMap["OAUTH2_PROXY_WHITELIST_DOMAINS"]).To(gomega.Equal(
			"primary.example.com,alias-a.example.com,alias-b.example.com",
		))
	})

	t.Run("normalizes primary whitelist host when additional FQDNs are set", func(t *testing.T) {
		g := gomega.NewWithT(t)

		primary := &url.URL{Scheme: "https", Host: "Example.COM:443"}
		opts := buildOAuth2ProxyOptions(primary, false, []string{"alias.example.com"})

		c := &corev1.Container{}
		for _, opt := range opts {
			opt(c, customization.DeploymentContext{})
		}

		envMap := make(map[string]string)
		for _, env := range c.Env {
			envMap[env.Name] = env.Value
		}

		// Issuer URL keeps the raw endpoint; whitelist matches browser Host spelling.
		g.Expect(envMap["OAUTH2_PROXY_OIDC_ISSUER_URL"]).To(gomega.Equal("https://Example.COM:443/idp/"))
		g.Expect(envMap["OAUTH2_PROXY_WHITELIST_DOMAINS"]).To(gomega.Equal(
			"example.com,alias.example.com",
		))
	})

	t.Run("combines OpenShift login and additional FQDNs", func(t *testing.T) {
		g := gomega.NewWithT(t)

		opts := buildOAuth2ProxyOptions(
			&url.URL{Scheme: "https", Host: "primary.example.com"},
			true, // openShiftLoginEnabled
			[]string{"alias.example.com"},
		)

		c := &corev1.Container{}
		for _, opt := range opts {
			opt(c, customization.DeploymentContext{})
		}

		envMap := make(map[string]string)
		for _, env := range c.Env {
			envMap[env.Name] = env.Value
		}

		g.Expect(envMap["OAUTH2_PROXY_REDIRECT_URL"]).To(gomega.Equal("/oauth2/callback"))
		g.Expect(envMap["OAUTH2_PROXY_REVERSE_PROXY"]).To(gomega.Equal("true"))
		g.Expect(envMap["OAUTH2_PROXY_INSECURE_OIDC_ALLOW_UNVERIFIED_EMAIL"]).To(gomega.Equal("true"))
		g.Expect(envMap["OAUTH2_PROXY_WHITELIST_DOMAINS"]).To(gomega.Equal(
			"primary.example.com,alias.example.com",
		))
	})
}

func TestUniqueAdditionalFQDNs(t *testing.T) {
	t.Parallel()

	t.Run("filters empty primary duplicates and trims", func(t *testing.T) {
		g := gomega.NewWithT(t)

		g.Expect(uniqueAdditionalFQDNs(t.Context(), "primary.example.com", []string{
			" alias-a.example.com ",
			"primary.example.com",
			"",
			"alias-a.example.com",
			"alias-b.example.com",
		})).To(gomega.Equal([]string{
			"alias-a.example.com",
			"alias-b.example.com",
		}))
	})

	t.Run("dedupes case-insensitively and strips default HTTPS port", func(t *testing.T) {
		g := gomega.NewWithT(t)

		g.Expect(uniqueAdditionalFQDNs(t.Context(), "Primary.Example.COM", []string{
			"PRIMARY.example.com",
			"primary.example.com:443",
			"Alias.Example.COM:443",
			"alias.example.com",
			"alias.example.com:8443",
			"other.example.com:80",
		})).To(gomega.Equal([]string{
			"alias.example.com",
			"alias.example.com:8443",
			"other.example.com:80",
		}))
	})

	t.Run("nil or empty input yields nil/empty result", func(t *testing.T) {
		g := gomega.NewWithT(t)

		g.Expect(uniqueAdditionalFQDNs(t.Context(), "primary.example.com", nil)).To(gomega.BeEmpty())
		g.Expect(uniqueAdditionalFQDNs(t.Context(), "primary.example.com", []string{})).To(gomega.BeEmpty())
	})
}

func TestNormalizeFQDNHost(t *testing.T) {
	t.Parallel()
	g := gomega.NewWithT(t)

	g.Expect(normalizeFQDNHost(" Example.COM:443 ")).To(gomega.Equal("example.com"))
	g.Expect(normalizeFQDNHost("example.com:80")).To(gomega.Equal("example.com:80"))
	g.Expect(normalizeFQDNHost("example.com:8443")).To(gomega.Equal("example.com:8443"))
	g.Expect(normalizeFQDNHost("example.com")).To(gomega.Equal("example.com"))
	g.Expect(normalizeFQDNHost("")).To(gomega.Equal(""))
}

func TestBuildDexOverlay(t *testing.T) {
	t.Run("nil spec returns overlay with configmap update", func(t *testing.T) {
		g := gomega.NewWithT(t)
		overlay := buildDexOverlay(nil, "dex-config-abc123", "")
		g.Expect(overlay).NotTo(gomega.BeNil())
	})

	t.Run("empty spec returns overlay with configmap update", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.DexDeploymentSpec{}
		overlay := buildDexOverlay(spec, "dex-config-abc123", "")
		g.Expect(overlay).NotTo(gomega.BeNil())
	})

	t.Run("dex resources are applied", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.DexDeploymentSpec{
			Dex: &konfluxv1alpha1.ContainerSpec{
				Resources: &corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("300m"),
						corev1.ResourceMemory: resource.MustParse("512Mi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("50m"),
						corev1.ResourceMemory: resource.MustParse("64Mi"),
					},
				},
			},
		}

		deployment := getUIDeployment(t, dexDeploymentName)
		overlay := buildDexOverlay(spec, "dex-config-abc123", "")
		err := overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		dexContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, dexContainerName)
		g.Expect(dexContainer).NotTo(gomega.BeNil())
		g.Expect(dexContainer.Resources.Limits.Cpu().String()).To(gomega.Equal("300m"))
		g.Expect(dexContainer.Resources.Limits.Memory().String()).To(gomega.Equal("512Mi"))
		g.Expect(dexContainer.Resources.Requests.Cpu().String()).To(gomega.Equal("50m"))
		g.Expect(dexContainer.Resources.Requests.Memory().String()).To(gomega.Equal("64Mi"))
	})

	t.Run("preserves existing container fields", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.DexDeploymentSpec{
			Dex: &konfluxv1alpha1.ContainerSpec{
				Resources: &corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("256Mi"),
					},
				},
			},
		}

		deployment := getUIDeployment(t, dexDeploymentName)
		dexContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, dexContainerName)
		g.Expect(dexContainer).NotTo(gomega.BeNil(), "dex container must exist in dex deployment")
		originalImage := dexContainer.Image
		originalArgs := dexContainer.Args

		overlay := buildDexOverlay(spec, "dex-config-abc123", "")
		err := overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		dexContainer = kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, dexContainerName)
		g.Expect(dexContainer).NotTo(gomega.BeNil())
		g.Expect(dexContainer.Image).To(gomega.Equal(originalImage))
		g.Expect(dexContainer.Args).To(gomega.Equal(originalArgs))
	})

	t.Run("updates configmap volume reference", func(t *testing.T) {
		g := gomega.NewWithT(t)
		deployment := getUIDeployment(t, dexDeploymentName)

		overlay := buildDexOverlay(nil, "dex-newconfig-xyz789", "")
		err := overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// Find the dex volume and verify ConfigMap name was updated
		dexVolume := kubernetes.FindVolume(deployment.Spec.Template.Spec.Volumes, dexConfigMapVolumeName)
		g.Expect(dexVolume).NotTo(gomega.BeNil(), "dex volume must exist")
		g.Expect(dexVolume.ConfigMap).NotTo(gomega.BeNil())
		g.Expect(dexVolume.ConfigMap.Name).To(gomega.Equal("dex-newconfig-xyz789"))
	})

	t.Run("stamps dex-secret-content-hash annotation when hash is provided", func(t *testing.T) {
		g := gomega.NewWithT(t)
		deployment := getUIDeployment(t, dexDeploymentName)

		const testHash = "a1b2c3d4e5"
		overlay := buildDexOverlay(nil, "dex-config-abc123", testHash)
		err := overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(deployment.Spec.Template.Annotations).To(gomega.HaveKeyWithValue(dexSecretHashAnnotation, testHash))
	})

	t.Run("removes dex-secret-content-hash annotation when hash is empty", func(t *testing.T) {
		g := gomega.NewWithT(t)
		deployment := getUIDeployment(t, dexDeploymentName)
		if deployment.Spec.Template.Annotations == nil {
			deployment.Spec.Template.Annotations = make(map[string]string)
		}
		deployment.Spec.Template.Annotations[dexSecretHashAnnotation] = "stale-hash"

		overlay := buildDexOverlay(nil, "dex-config-abc123", "")
		err := overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(deployment.Spec.Template.Annotations).NotTo(gomega.HaveKey(dexSecretHashAnnotation))
	})
}

func TestApplyUIServiceAccountCustomizations(t *testing.T) {
	endpoint, err := url.Parse("https://dex.example.com:9443")
	if err != nil {
		t.Fatalf("failed to parse endpoint: %v", err)
	}

	t.Run("adds OpenShift redirect URI annotation to dex service account", func(t *testing.T) {
		g := gomega.NewWithT(t)
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "dex"}}

		applyUIServiceAccountCustomizations(sa, true, endpoint)

		g.Expect(sa.Annotations).To(gomega.HaveKeyWithValue(
			dex.OpenShiftRedirectURIAnnotation,
			"https://dex.example.com:9443/idp/callback",
		))
	})

	t.Run("initializes annotations map when nil", func(t *testing.T) {
		g := gomega.NewWithT(t)
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "dex"}}

		applyUIServiceAccountCustomizations(sa, true, endpoint)

		g.Expect(sa.Annotations).NotTo(gomega.BeNil())
	})

	t.Run("does not modify dex service account when OpenShift login is disabled", func(t *testing.T) {
		g := gomega.NewWithT(t)
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "dex"}}

		applyUIServiceAccountCustomizations(sa, false, endpoint)

		g.Expect(sa.Annotations).To(gomega.BeEmpty())
	})

	t.Run("preserves existing annotations when OpenShift login is disabled", func(t *testing.T) {
		g := gomega.NewWithT(t)
		sa := &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Name: "dex",
				Annotations: map[string]string{
					"example.com/existing": "value",
				},
			},
		}

		applyUIServiceAccountCustomizations(sa, false, endpoint)

		g.Expect(sa.Annotations).To(gomega.HaveKeyWithValue("example.com/existing", "value"))
		g.Expect(sa.Annotations).NotTo(gomega.HaveKey(dex.OpenShiftRedirectURIAnnotation))
	})

	t.Run("does not modify non-dex service accounts", func(t *testing.T) {
		g := gomega.NewWithT(t)
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "proxy"}}

		applyUIServiceAccountCustomizations(sa, true, endpoint)

		g.Expect(sa.Annotations).To(gomega.BeEmpty())
	})

	t.Run("overwrites existing redirect URI annotation", func(t *testing.T) {
		g := gomega.NewWithT(t)
		sa := &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Name: "dex",
				Annotations: map[string]string{
					dex.OpenShiftRedirectURIAnnotation: "https://old.example.com/idp/callback",
				},
			},
		}

		applyUIServiceAccountCustomizations(sa, true, endpoint)

		g.Expect(sa.Annotations).To(gomega.HaveKeyWithValue(
			dex.OpenShiftRedirectURIAnnotation,
			"https://dex.example.com:9443/idp/callback",
		))
	})
}

// buildUIFromSpec creates a KonfluxUI CR from a spec for testing purposes.
func buildUIFromSpec(spec konfluxv1alpha1.KonfluxUISpec) *konfluxv1alpha1.KonfluxUI {
	return &konfluxv1alpha1.KonfluxUI{
		ObjectMeta: metav1.ObjectMeta{
			Name: "konflux-ui",
		},
		Spec: spec,
	}
}

func TestApplyUIDeploymentCustomizations(t *testing.T) {
	const testConfigMapName = "dex-config-test123"

	t.Run("applies customizations to proxy deployment", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{
			KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
				Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{
					ReverseProxy: &konfluxv1alpha1.ContainerSpec{
						Resources: &corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceCPU: resource.MustParse("1"),
							},
						},
					},
				},
			},
		})

		deployment := getUIDeployment(t, proxyDeploymentName)
		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		rpContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil())
		g.Expect(rpContainer.Resources.Limits.Cpu().String()).To(gomega.Equal("1"))
	})

	t.Run("applies customizations to dex deployment", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{
			KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
				Dex: &konfluxv1alpha1.DexDeploymentSpec{
					Dex: &konfluxv1alpha1.ContainerSpec{
						Resources: &corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceMemory: resource.MustParse("512Mi"),
							},
						},
					},
				},
			},
		})

		deployment := getUIDeployment(t, dexDeploymentName)
		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		dexContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, dexContainerName)
		g.Expect(dexContainer).NotTo(gomega.BeNil())
		g.Expect(dexContainer.Resources.Limits.Memory().String()).To(gomega.Equal("512Mi"))
	})

	t.Run("ignores unknown deployment names", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{
			KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
				Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{
					ReverseProxy: &konfluxv1alpha1.ContainerSpec{
						Resources: &corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceCPU: resource.MustParse("1"),
							},
						},
					},
				},
			},
		})

		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "unknown-deployment"},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{Name: "app", Image: "app:v1"},
						},
					},
				},
			},
		}

		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// Should not panic and container should be unchanged
		g.Expect(deployment.Spec.Template.Spec.Containers[0].Resources.Limits).To(gomega.BeNil())
	})

	t.Run("handles nil proxy spec", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{
			KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
				Proxy: nil,
			},
		})

		deployment := getUIDeployment(t, proxyDeploymentName)
		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// Should not panic
		rpContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil())
	})

	t.Run("handles nil dex spec", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{
			KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
				Dex: nil,
			},
		})

		deployment := getUIDeployment(t, dexDeploymentName)
		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// Should not panic
		dexContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, dexContainerName)
		g.Expect(dexContainer).NotTo(gomega.BeNil())
	})

	t.Run("handles empty spec", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{})

		deployment := getUIDeployment(t, proxyDeploymentName)
		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// Should not panic
		g.Expect(deployment.Spec.Template.Spec.Containers).NotTo(gomega.BeEmpty())
	})

	t.Run("applies replicas to proxy deployment", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{
			KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
				Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{
					Replicas: 3,
				},
			},
		})

		deployment := getUIDeployment(t, proxyDeploymentName)
		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(deployment.Spec.Replicas).NotTo(gomega.BeNil())
		g.Expect(*deployment.Spec.Replicas).To(gomega.Equal(int32(3)))
	})

	t.Run("applies replicas to dex deployment", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{
			KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
				Dex: &konfluxv1alpha1.DexDeploymentSpec{
					Replicas: 2,
				},
			},
		})

		deployment := getUIDeployment(t, dexDeploymentName)
		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(deployment.Spec.Replicas).NotTo(gomega.BeNil())
		g.Expect(*deployment.Spec.Replicas).To(gomega.Equal(int32(2)))
	})

	t.Run("applies default replicas when using default value", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{
			KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
				Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{
					Replicas: 1, // default value
				},
			},
		})

		deployment := getUIDeployment(t, proxyDeploymentName)
		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(deployment.Spec.Replicas).NotTo(gomega.BeNil())
		g.Expect(*deployment.Spec.Replicas).To(gomega.Equal(int32(1)))
	})

	t.Run("does not modify replicas when proxy spec is nil", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{
			KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
				Proxy: nil,
			},
		})

		deployment := getUIDeployment(t, proxyDeploymentName)
		originalReplicas := deployment.Spec.Replicas
		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(deployment.Spec.Replicas).To(gomega.Equal(originalReplicas))
	})

	t.Run("applies replicas together with container resources", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{
			KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
				Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{
					Replicas: 5,
					ReverseProxy: &konfluxv1alpha1.ContainerSpec{
						Resources: &corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceCPU: resource.MustParse("2"),
							},
						},
					},
				},
			},
		})

		deployment := getUIDeployment(t, proxyDeploymentName)
		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// Check replicas
		g.Expect(deployment.Spec.Replicas).NotTo(gomega.BeNil())
		g.Expect(*deployment.Spec.Replicas).To(gomega.Equal(int32(5)))

		// Check container resources
		rpContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil())
		g.Expect(rpContainer.Resources.Limits.Cpu().String()).To(gomega.Equal("2"))
	})

	t.Run("updates dex configmap volume reference", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{})

		deployment := getUIDeployment(t, dexDeploymentName)
		err := applyUIDeploymentCustomizations(deployment, ui, nil, "dex-custom-config-abc", "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// Find the dex volume and verify ConfigMap name was updated
		dexVolume := kubernetes.FindVolume(deployment.Spec.Template.Spec.Volumes, dexConfigMapVolumeName)
		g.Expect(dexVolume).NotTo(gomega.BeNil(), "dex volume must exist")
		g.Expect(dexVolume.ConfigMap).NotTo(gomega.BeNil())
		g.Expect(dexVolume.ConfigMap.Name).To(gomega.Equal("dex-custom-config-abc"))
	})

	t.Run("updates segment secret volume reference when configured", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{})

		deployment := getUIDeployment(t, proxyDeploymentName)
		hashedSecretName := "segment-bridge-config-abc1234567"
		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, hashedSecretName, "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// Find the segment-bridge-config volume and verify Secret name was updated
		segmentVolume := kubernetes.FindVolume(deployment.Spec.Template.Spec.Volumes, segmentSecretVolume)
		g.Expect(segmentVolume).NotTo(gomega.BeNil(), "segment-bridge-config volume must exist")
		g.Expect(segmentVolume.Secret).NotTo(gomega.BeNil())
		g.Expect(segmentVolume.Secret.SecretName).To(gomega.Equal(hashedSecretName))
	})

	t.Run("does not update segment secret volume when not configured", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{})

		deployment := getUIDeployment(t, proxyDeploymentName)

		// Get the original secret name
		origVol := kubernetes.FindVolume(deployment.Spec.Template.Spec.Volumes, segmentSecretVolume)
		g.Expect(origVol).NotTo(gomega.BeNil())
		g.Expect(origVol.Secret).NotTo(gomega.BeNil())
		originalSecretName := origVol.Secret.SecretName

		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// Volume should retain its original secret name
		segmentVolume := kubernetes.FindVolume(deployment.Spec.Template.Spec.Volumes, segmentSecretVolume)
		g.Expect(segmentVolume).NotTo(gomega.BeNil(), "segment-bridge-config volume must exist")
		g.Expect(segmentVolume.Secret).NotTo(gomega.BeNil())
		g.Expect(segmentVolume.Secret.SecretName).To(gomega.Equal(originalSecretName))
	})

	t.Run("applies dex secret hash annotation to dex deployment", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{})

		deployment := getUIDeployment(t, dexDeploymentName)
		const testHash = "dex-secret-hash-123"
		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", testHash, "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(deployment.Spec.Template.Annotations).To(gomega.HaveKeyWithValue(dexSecretHashAnnotation, testHash))
	})
}

func TestApplyUIDeploymentCustomizations_ResourceMerging(t *testing.T) {
	const testConfigMapName = "dex-config-test123"

	t.Run("merges limits without affecting requests", func(t *testing.T) {
		g := gomega.NewWithT(t)

		// Get deployment and set existing requests
		deployment := getUIDeployment(t, proxyDeploymentName)
		rpContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil(), "reverse-proxy container must exist")
		rpContainer.Resources.Requests = corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("50m"),
			corev1.ResourceMemory: resource.MustParse("64Mi"),
		}

		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{
			KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
				Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{
					ReverseProxy: &konfluxv1alpha1.ContainerSpec{
						Resources: &corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceCPU: resource.MustParse("500m"),
							},
						},
					},
				},
			},
		})

		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		rpContainer = kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil())
		g.Expect(rpContainer.Resources.Limits.Cpu().String()).To(gomega.Equal("500m"))
		g.Expect(rpContainer.Resources.Requests.Cpu().String()).To(gomega.Equal("50m"))
		g.Expect(rpContainer.Resources.Requests.Memory().String()).To(gomega.Equal("64Mi"))
	})

	t.Run("merges requests without affecting limits", func(t *testing.T) {
		g := gomega.NewWithT(t)

		// Get deployment and set existing limits
		deployment := getUIDeployment(t, proxyDeploymentName)
		rpContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil(), "reverse-proxy container must exist")
		rpContainer.Resources.Limits = corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("1"),
			corev1.ResourceMemory: resource.MustParse("512Mi"),
		}

		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{
			KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
				Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{
					ReverseProxy: &konfluxv1alpha1.ContainerSpec{
						Resources: &corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU: resource.MustParse("100m"),
							},
						},
					},
				},
			},
		})

		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		rpContainer = kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil())
		g.Expect(rpContainer.Resources.Limits.Cpu().String()).To(gomega.Equal("1"))
		g.Expect(rpContainer.Resources.Limits.Memory().String()).To(gomega.Equal("512Mi"))
		g.Expect(rpContainer.Resources.Requests.Cpu().String()).To(gomega.Equal("100m"))
	})
}

func TestProxyDeploymentTokenHotReload(t *testing.T) {
	deployment := getUIDeployment(t, proxyDeploymentName)
	spec := deployment.Spec.Template.Spec

	t.Run("no config-refresh sidecar container", func(t *testing.T) {
		g := gomega.NewWithT(t)
		container := kubernetes.FindContainer(spec.Containers, "config-refresh")
		g.Expect(container).To(gomega.BeNil(),
			"config-refresh sidecar must not exist — token/cert refresh is handled by Caddy plugins")
	})

	t.Run("reverse-proxy container mounts token volumes", func(t *testing.T) {
		g := gomega.NewWithT(t)
		container := kubernetes.FindContainer(spec.Containers, "reverse-proxy")
		g.Expect(container).NotTo(gomega.BeNil())
		mountNames := make([]string, 0, len(container.VolumeMounts))
		for _, m := range container.VolumeMounts {
			mountNames = append(mountNames, m.Name)
		}
		g.Expect(mountNames).To(gomega.ContainElement("kube-api-token"),
			"reverse-proxy must mount the projected SA token volume")
		g.Expect(mountNames).To(gomega.ContainElement("backend-token"),
			"reverse-proxy must mount the backend token volume")
	})

	t.Run("projected service account token volume exists with short TTL", func(t *testing.T) {
		g := gomega.NewWithT(t)
		tokenVolume := kubernetes.FindVolume(spec.Volumes, "kube-api-token")
		g.Expect(tokenVolume).NotTo(gomega.BeNil(), "kube-api-token projected volume must exist")
		g.Expect(tokenVolume.Projected).NotTo(gomega.BeNil())
		g.Expect(tokenVolume.Projected.Sources).NotTo(gomega.BeEmpty())

		var saTokenSource *corev1.ServiceAccountTokenProjection
		for _, src := range tokenVolume.Projected.Sources {
			if src.ServiceAccountToken != nil {
				saTokenSource = src.ServiceAccountToken
				break
			}
		}
		g.Expect(saTokenSource).NotTo(gomega.BeNil(), "projected volume must include a serviceAccountToken source")
		g.Expect(*saTokenSource.ExpirationSeconds).To(gomega.BeNumerically("<=", 3600),
			"token TTL must be short-lived (<=1h) for security")
	})

	t.Run("no long-lived service account token secret volume", func(t *testing.T) {
		g := gomega.NewWithT(t)
		for _, vol := range spec.Volumes {
			if vol.Secret != nil {
				g.Expect(vol.Secret.SecretName).NotTo(gomega.Equal("proxy"),
					"must not mount the long-lived service account token secret")
			}
		}
	})
}

func TestProxyDeploymentRunAsUser(t *testing.T) {
	const testConfigMapName = "dex-config-test123"

	newOpenShiftInfo := func(t *testing.T) *clusterinfo.Info {
		t.Helper()
		info, err := clusterinfo.DetectWithClient(&mockDiscoveryClient{
			resources: map[string]*metav1.APIResourceList{
				"config.openshift.io/v1": {APIResources: []metav1.APIResource{{Kind: "ClusterVersion"}}},
			},
			serverVersion: &version.Info{GitVersion: "v1.29.0"},
		})
		if err != nil {
			t.Fatalf("failed to create OpenShift cluster info: %v", err)
		}
		return info
	}

	newDefaultInfo := func(t *testing.T) *clusterinfo.Info {
		t.Helper()
		info, err := clusterinfo.DetectWithClient(&mockDiscoveryClient{
			resources:     map[string]*metav1.APIResourceList{},
			serverVersion: &version.Info{GitVersion: "v1.29.0"},
		})
		if err != nil {
			t.Fatalf("failed to create default cluster info: %v", err)
		}
		return info
	}

	t.Run("sets runAsUser on non-OpenShift clusters", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{})
		deployment := getUIDeployment(t, proxyDeploymentName)

		err := applyUIDeploymentCustomizations(deployment, ui, newDefaultInfo(t), testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		rpContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil())
		g.Expect(rpContainer.SecurityContext).NotTo(gomega.BeNil())
		g.Expect(rpContainer.SecurityContext.RunAsUser).NotTo(gomega.BeNil())
		g.Expect(*rpContainer.SecurityContext.RunAsUser).To(gomega.Equal(int64(1001)))
	})

	t.Run("sets runAsUser when clusterInfo is nil", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{})
		deployment := getUIDeployment(t, proxyDeploymentName)

		err := applyUIDeploymentCustomizations(deployment, ui, nil, testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		rpContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil())
		g.Expect(rpContainer.SecurityContext).NotTo(gomega.BeNil())
		g.Expect(rpContainer.SecurityContext.RunAsUser).NotTo(gomega.BeNil())
		g.Expect(*rpContainer.SecurityContext.RunAsUser).To(gomega.Equal(int64(1001)))
	})

	t.Run("does not set runAsUser on OpenShift", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := buildUIFromSpec(konfluxv1alpha1.KonfluxUISpec{})
		deployment := getUIDeployment(t, proxyDeploymentName)

		err := applyUIDeploymentCustomizations(deployment, ui, newOpenShiftInfo(t), testConfigMapName, "", "", "", testEndpoint, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		rpContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, reverseProxyContainerName)
		g.Expect(rpContainer).NotTo(gomega.BeNil())
		if rpContainer.SecurityContext != nil {
			g.Expect(rpContainer.SecurityContext.RunAsUser).To(gomega.BeNil(),
				"OpenShift SCCs manage runAsUser; the operator must not set it")
		}
	})
}

func TestAppendEndpointOverlays(t *testing.T) {
	t.Run("nil endpoints returns unchanged slices", func(t *testing.T) {
		g := gomega.NewWithT(t)
		initOpts, podOpts, err := appendEndpointOverlays(nil, nil, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(initOpts).To(gomega.BeNil())
		g.Expect(podOpts).To(gomega.BeNil())
	})

	t.Run("empty endpoints returns unchanged slices", func(t *testing.T) {
		g := gomega.NewWithT(t)
		initOpts, podOpts, err := appendEndpointOverlays(&konfluxv1alpha1.ProxyEndpointsSpec{}, nil, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(initOpts).To(gomega.BeNil())
		g.Expect(podOpts).To(gomega.BeNil())
	})

	t.Run("disabled endpoints are skipped", func(t *testing.T) {
		g := gomega.NewWithT(t)
		endpoints := &konfluxv1alpha1.ProxyEndpointsSpec{
			Kite:        &konfluxv1alpha1.KiteEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: false}},
			KubeArchive: &konfluxv1alpha1.KubeArchiveEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: false}},
			Watson:      &konfluxv1alpha1.WatsonEndpointSpec{Enabled: false},
		}
		initOpts, podOpts, err := appendEndpointOverlays(endpoints, nil, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(initOpts).To(gomega.BeNil())
		g.Expect(podOpts).To(gomega.BeNil())
	})

	t.Run("kite enabled sets env vars on init container", func(t *testing.T) {
		g := gomega.NewWithT(t)
		endpoints := &konfluxv1alpha1.ProxyEndpointsSpec{
			Kite: &konfluxv1alpha1.KiteEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: true}},
		}

		initOpts, _, err := appendEndpointOverlays(endpoints, nil, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		c := applyContainerOpts(initOpts)
		envMap := envToMap(c.Env)

		g.Expect(envMap).To(gomega.HaveKeyWithValue("KITE_ENABLED", "true"))
	})

	t.Run("kite with custom hostname sets KITE_HOSTNAME", func(t *testing.T) {
		g := gomega.NewWithT(t)
		endpoints := &konfluxv1alpha1.ProxyEndpointsSpec{
			Kite: &konfluxv1alpha1.KiteEndpointSpec{
				EndpointSpec: konfluxv1alpha1.EndpointSpec{
					Enabled:  true,
					Hostname: "custom-kite.svc.cluster.local",
				},
			},
		}

		initOpts, _, err := appendEndpointOverlays(endpoints, nil, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		c := applyContainerOpts(initOpts)
		envMap := envToMap(c.Env)

		g.Expect(envMap).To(gomega.HaveKeyWithValue("KITE_ENABLED", "true"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("KITE_HOSTNAME", "custom-kite.svc.cluster.local"))
	})

	t.Run("kubearchive enabled sets env vars on init container", func(t *testing.T) {
		g := gomega.NewWithT(t)
		endpoints := &konfluxv1alpha1.ProxyEndpointsSpec{
			KubeArchive: &konfluxv1alpha1.KubeArchiveEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: true}},
		}

		initOpts, _, err := appendEndpointOverlays(endpoints, nil, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		c := applyContainerOpts(initOpts)
		envMap := envToMap(c.Env)

		g.Expect(envMap).To(gomega.HaveKeyWithValue("KUBEARCHIVE_ENABLED", "true"))
	})

	t.Run("kubearchive with custom hostname sets KUBEARCHIVE_HOSTNAME", func(t *testing.T) {
		g := gomega.NewWithT(t)
		endpoints := &konfluxv1alpha1.ProxyEndpointsSpec{
			KubeArchive: &konfluxv1alpha1.KubeArchiveEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{
				Enabled:  true,
				Hostname: "kubearchive-api.product-kubearchive.svc.cluster.local",
			}},
		}

		initOpts, _, err := appendEndpointOverlays(endpoints, nil, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		c := applyContainerOpts(initOpts)
		envMap := envToMap(c.Env)

		g.Expect(envMap).To(gomega.HaveKeyWithValue("KUBEARCHIVE_ENABLED", "true"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("KUBEARCHIVE_HOSTNAME", "kubearchive-api.product-kubearchive.svc.cluster.local"))
	})

	t.Run("watson with custom hostname sets WATSON_HOSTNAME", func(t *testing.T) {
		g := gomega.NewWithT(t)
		endpoints := &konfluxv1alpha1.ProxyEndpointsSpec{
			Watson: &konfluxv1alpha1.WatsonEndpointSpec{
				Enabled:    true,
				Hostname:   "watson.internal.svc.cluster.local",
				SecretName: "watson-secret",
			},
		}

		initOpts, _, err := appendEndpointOverlays(endpoints, nil, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		c := applyContainerOpts(initOpts)
		envMap := envToMap(c.Env)

		g.Expect(envMap).To(gomega.HaveKeyWithValue("WATSON_ENABLED", "true"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("WATSON_HOSTNAME", "watson.internal.svc.cluster.local"))
	})

	t.Run("endpoint hostnames that are not DNS names are rejected", func(t *testing.T) {
		g := gomega.NewWithT(t)
		cases := []struct {
			name      string
			endpoints *konfluxv1alpha1.ProxyEndpointsSpec
		}{
			{
				name: "kite",
				endpoints: &konfluxv1alpha1.ProxyEndpointsSpec{
					Kite: &konfluxv1alpha1.KiteEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: true, Hostname: "kite.example/extra"}},
				},
			},
			{
				name: "kubearchive",
				endpoints: &konfluxv1alpha1.ProxyEndpointsSpec{
					KubeArchive: &konfluxv1alpha1.KubeArchiveEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: true, Hostname: "archive.example com"}},
				},
			},
			{
				name: "watson",
				endpoints: &konfluxv1alpha1.ProxyEndpointsSpec{
					Watson: &konfluxv1alpha1.WatsonEndpointSpec{Enabled: true, Hostname: "watson.example\"x", SecretName: "watson-secret"},
				},
			},
		}
		for _, tc := range cases {
			_, _, err := appendEndpointOverlays(tc.endpoints, nil, nil)
			g.Expect(err).To(gomega.HaveOccurred(), tc.name)
		}
	})

	t.Run("watson enabled sets env vars and updates secret volume", func(t *testing.T) {
		g := gomega.NewWithT(t)
		endpoints := &konfluxv1alpha1.ProxyEndpointsSpec{
			Watson: &konfluxv1alpha1.WatsonEndpointSpec{
				Enabled:    true,
				SecretName: "my-watson-secret",
			},
		}

		initOpts, podOpts, err := appendEndpointOverlays(endpoints, nil, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		c := applyContainerOpts(initOpts)
		envMap := envToMap(c.Env)

		g.Expect(envMap).To(gomega.HaveKeyWithValue("WATSON_ENABLED", "true"))
		g.Expect(podOpts).NotTo(gomega.BeEmpty(), "watson should add pod-level options for the secret volume update")
	})

	t.Run("watson without secret name returns error", func(t *testing.T) {
		g := gomega.NewWithT(t)
		endpoints := &konfluxv1alpha1.ProxyEndpointsSpec{
			Watson: &konfluxv1alpha1.WatsonEndpointSpec{
				Enabled: true,
			},
		}

		_, _, err := appendEndpointOverlays(endpoints, nil, nil)
		g.Expect(err).To(gomega.HaveOccurred())
		g.Expect(err.Error()).To(gomega.ContainSubstring("secretName"))
	})

	t.Run("all endpoints enabled together", func(t *testing.T) {
		g := gomega.NewWithT(t)
		endpoints := &konfluxv1alpha1.ProxyEndpointsSpec{
			Kite:        &konfluxv1alpha1.KiteEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: true}},
			KubeArchive: &konfluxv1alpha1.KubeArchiveEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: true, Hostname: "ka.ns.svc.cluster.local"}},
			Watson:      &konfluxv1alpha1.WatsonEndpointSpec{Enabled: true, SecretName: "watson-secret"},
		}

		initOpts, podOpts, err := appendEndpointOverlays(endpoints, nil, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		c := applyContainerOpts(initOpts)
		envMap := envToMap(c.Env)

		g.Expect(envMap).To(gomega.HaveKeyWithValue("KITE_ENABLED", "true"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("KUBEARCHIVE_ENABLED", "true"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("KUBEARCHIVE_HOSTNAME", "ka.ns.svc.cluster.local"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("WATSON_ENABLED", "true"))
		g.Expect(podOpts).NotTo(gomega.BeEmpty())
	})

	t.Run("watson secret volume update applied to deployment", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.ProxyDeploymentSpec{
			Endpoints: &konfluxv1alpha1.ProxyEndpointsSpec{
				Watson: &konfluxv1alpha1.WatsonEndpointSpec{
					Enabled:    true,
					SecretName: "my-watson-creds",
				},
			},
		}

		deployment := getUIDeployment(t, proxyDeploymentName)
		overlay, err := buildProxyOverlay(spec, nil, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		err = overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		watsonVolume := kubernetes.FindVolume(deployment.Spec.Template.Spec.Volumes, watsonConfigVolumeName)
		g.Expect(watsonVolume).NotTo(gomega.BeNil(), "watson-config volume must exist")
		g.Expect(watsonVolume.Secret).NotTo(gomega.BeNil())
		g.Expect(watsonVolume.Secret.SecretName).To(gomega.Equal("my-watson-creds"))

		initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
		g.Expect(initContainer).NotTo(gomega.BeNil())
		envMap := envToMap(initContainer.Env)
		g.Expect(envMap).To(gomega.HaveKeyWithValue("WATSON_ENABLED", "true"))
	})

	t.Run("kite enabled sets env on init container in deployment", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.ProxyDeploymentSpec{
			Endpoints: &konfluxv1alpha1.ProxyEndpointsSpec{
				Kite: &konfluxv1alpha1.KiteEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: true}},
			},
		}

		deployment := getUIDeployment(t, proxyDeploymentName)
		overlay, err := buildProxyOverlay(spec, nil, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		err = overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
		g.Expect(initContainer).NotTo(gomega.BeNil())
		envMap := envToMap(initContainer.Env)
		g.Expect(envMap).To(gomega.HaveKeyWithValue("KITE_ENABLED", "true"))
	})

	t.Run("tektonResults with hostname sets TEKTON_RESULTS_HOSTNAME on init container", func(t *testing.T) {
		g := gomega.NewWithT(t)
		tektonResults := &konfluxv1alpha1.TektonResultsSpec{
			Hostname: "tekton-results-api-service.openshift-pipelines.svc.cluster.local",
		}

		initOpts, err := appendTektonResultsOverlays(tektonResults, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		c := applyContainerOpts(initOpts)
		envMap := envToMap(c.Env)

		g.Expect(envMap).To(gomega.HaveKeyWithValue(
			"TEKTON_RESULTS_HOSTNAME",
			"tekton-results-api-service.openshift-pipelines.svc.cluster.local",
		))
	})

	t.Run("tektonResults with empty hostname clears TEKTON_RESULTS_HOSTNAME", func(t *testing.T) {
		g := gomega.NewWithT(t)
		withHostname := &konfluxv1alpha1.TektonResultsSpec{
			Hostname: "tekton-results-api-service.tekton-pipelines.svc.cluster.local",
		}
		cleared := &konfluxv1alpha1.TektonResultsSpec{}

		initOpts, err := appendTektonResultsOverlays(withHostname, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		c := applyContainerOpts(initOpts)
		g.Expect(envToMap(c.Env)).To(gomega.HaveKeyWithValue(
			"TEKTON_RESULTS_HOSTNAME",
			"tekton-results-api-service.tekton-pipelines.svc.cluster.local",
		))

		clearOpts, err := appendTektonResultsOverlays(cleared, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		for _, opt := range clearOpts {
			opt(c, customization.DeploymentContext{})
		}
		g.Expect(envToMap(c.Env)).To(gomega.HaveKeyWithValue("TEKTON_RESULTS_HOSTNAME", ""))
	})

	t.Run("nil tektonResults leaves TEKTON_RESULTS_HOSTNAME unchanged", func(t *testing.T) {
		g := gomega.NewWithT(t)
		c := &corev1.Container{
			Env: []corev1.EnvVar{
				{Name: "TEKTON_RESULTS_HOSTNAME", Value: "stale.example.svc.cluster.local"},
			},
		}

		initOpts, err := appendTektonResultsOverlays(nil, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		for _, opt := range initOpts {
			opt(c, customization.DeploymentContext{})
		}

		g.Expect(envToMap(c.Env)).To(gomega.HaveKeyWithValue(
			"TEKTON_RESULTS_HOSTNAME", "stale.example.svc.cluster.local",
		))
	})

	t.Run("tektonResults hostname that is not a DNS name is rejected", func(t *testing.T) {
		g := gomega.NewWithT(t)
		_, err := appendTektonResultsOverlays(&konfluxv1alpha1.TektonResultsSpec{
			Hostname: "results.example\\nbad",
		}, nil)
		g.Expect(err).To(gomega.HaveOccurred())
	})

	t.Run("tektonResults hostname applied to proxy deployment init container", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.ProxyDeploymentSpec{
			TektonResults: &konfluxv1alpha1.TektonResultsSpec{
				Hostname: "tekton-results-api-service.tekton-pipelines.svc.cluster.local",
			},
		}

		deployment := getUIDeployment(t, proxyDeploymentName)
		overlay, err := buildProxyOverlay(spec, nil, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		err = overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
		g.Expect(initContainer).NotTo(gomega.BeNil())
		envMap := envToMap(initContainer.Env)
		g.Expect(envMap).To(gomega.HaveKeyWithValue(
			"TEKTON_RESULTS_HOSTNAME",
			"tekton-results-api-service.tekton-pipelines.svc.cluster.local",
		))
	})

	t.Run("clearing tektonResults hostname resets TEKTON_RESULTS_HOSTNAME on deployment", func(t *testing.T) {
		g := gomega.NewWithT(t)
		withHostname := &konfluxv1alpha1.ProxyDeploymentSpec{
			TektonResults: &konfluxv1alpha1.TektonResultsSpec{
				Hostname: "tekton-results-api-service.tekton-pipelines.svc.cluster.local",
			},
		}
		cleared := &konfluxv1alpha1.ProxyDeploymentSpec{
			TektonResults: &konfluxv1alpha1.TektonResultsSpec{},
		}

		deployment := getUIDeployment(t, proxyDeploymentName)
		oauthOpts := buildOAuth2ProxyOptions(testEndpoint, false, nil)

		overlay, err := buildProxyOverlay(withHostname, nil, "", "", false, oauthOpts...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(overlay.ApplyToDeployment(deployment)).To(gomega.Succeed())

		initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
		g.Expect(initContainer).NotTo(gomega.BeNil())
		g.Expect(envToMap(initContainer.Env)).To(gomega.HaveKey("TEKTON_RESULTS_HOSTNAME"))

		overlay, err = buildProxyOverlay(cleared, nil, "", "", false, oauthOpts...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(overlay.ApplyToDeployment(deployment)).To(gomega.Succeed())

		initContainer = kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
		g.Expect(initContainer).NotTo(gomega.BeNil())
		g.Expect(envToMap(initContainer.Env)).To(gomega.HaveKeyWithValue("TEKTON_RESULTS_HOSTNAME", ""))
	})
}

func TestRuntimeConfigOverlays(t *testing.T) {
	t.Run("nil runtimeConfig returns nil", func(t *testing.T) {
		g := gomega.NewWithT(t)
		initOpts := runtimeConfigOverlays(nil)
		g.Expect(initOpts).To(gomega.BeNil())
	})

	t.Run("empty runtimeConfig returns empty slice", func(t *testing.T) {
		g := gomega.NewWithT(t)
		initOpts := runtimeConfigOverlays(&konfluxv1alpha1.RuntimeConfigSpec{})
		g.Expect(initOpts).To(gomega.BeEmpty())
	})

	t.Run("chatBot enabled sets RUNTIME_CHAT_BOT_ENABLED", func(t *testing.T) {
		g := gomega.NewWithT(t)
		rc := &konfluxv1alpha1.RuntimeConfigSpec{
			ChatBot: &konfluxv1alpha1.ChatBotConfig{
				Enabled: ptr.To(false),
			},
		}
		initOpts := runtimeConfigOverlays(rc)
		c := applyContainerOpts(initOpts)
		envMap := envToMap(c.Env)
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_CHAT_BOT_ENABLED", "false"))
	})

	t.Run("monitoring with all fields sets all RUNTIME_MONITORING_* env vars", func(t *testing.T) {
		g := gomega.NewWithT(t)
		rc := &konfluxv1alpha1.RuntimeConfigSpec{
			Monitoring: &konfluxv1alpha1.MonitoringConfig{
				Enabled:          ptr.To(true),
				DSN:              "https://example@sentry.io/123",
				Environment:      "staging",
				Cluster:          "stone-stage-p01",
				SampleRateErrors: "1.0",
			},
		}
		initOpts := runtimeConfigOverlays(rc)
		c := applyContainerOpts(initOpts)
		envMap := envToMap(c.Env)
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_ENABLED", "true"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_DSN", "https://example@sentry.io/123"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_ENVIRONMENT", "staging"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_CLUSTER", "stone-stage-p01"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_SAMPLE_RATE_ERRORS", "1.0"))
	})

	t.Run("partial monitoring config only sets provided fields", func(t *testing.T) {
		g := gomega.NewWithT(t)
		rc := &konfluxv1alpha1.RuntimeConfigSpec{
			Monitoring: &konfluxv1alpha1.MonitoringConfig{
				Enabled: ptr.To(true),
				DSN:     "https://dsn@sentry.io/1",
			},
		}
		initOpts := runtimeConfigOverlays(rc)
		c := applyContainerOpts(initOpts)
		envMap := envToMap(c.Env)
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_ENABLED", "true"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_DSN", "https://dsn@sentry.io/1"))
		g.Expect(envMap).NotTo(gomega.HaveKey("RUNTIME_MONITORING_ENVIRONMENT"))
		g.Expect(envMap).NotTo(gomega.HaveKey("RUNTIME_MONITORING_CLUSTER"))
		g.Expect(envMap).NotTo(gomega.HaveKey("RUNTIME_MONITORING_SAMPLE_RATE_ERRORS"))
	})

	t.Run("full config sets all env vars", func(t *testing.T) {
		g := gomega.NewWithT(t)
		rc := &konfluxv1alpha1.RuntimeConfigSpec{
			ChatBot: &konfluxv1alpha1.ChatBotConfig{Enabled: ptr.To(true)},
			Monitoring: &konfluxv1alpha1.MonitoringConfig{
				Enabled:          ptr.To(true),
				DSN:              "https://dsn@sentry.io/1",
				Environment:      "production",
				Cluster:          "prod-01",
				SampleRateErrors: "0.5",
			},
		}
		initOpts := runtimeConfigOverlays(rc)
		c := applyContainerOpts(initOpts)
		envMap := envToMap(c.Env)
		g.Expect(envMap).To(gomega.HaveLen(6))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_CHAT_BOT_ENABLED", "true"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_ENABLED", "true"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_DSN", "https://dsn@sentry.io/1"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_ENVIRONMENT", "production"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_CLUSTER", "prod-01"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_SAMPLE_RATE_ERRORS", "0.5"))
	})

	t.Run("runtime config env vars applied to deployment init container", func(t *testing.T) {
		g := gomega.NewWithT(t)
		rc := &konfluxv1alpha1.RuntimeConfigSpec{
			ChatBot:    &konfluxv1alpha1.ChatBotConfig{Enabled: ptr.To(false)},
			Monitoring: &konfluxv1alpha1.MonitoringConfig{Enabled: ptr.To(true)},
		}

		deployment := getUIDeployment(t, proxyDeploymentName)
		overlay, err := buildProxyOverlay(nil, rc, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		err = overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
		g.Expect(initContainer).NotTo(gomega.BeNil())
		envMap := envToMap(initContainer.Env)
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_CHAT_BOT_ENABLED", "false"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_MONITORING_ENABLED", "true"))
	})

	t.Run("runtime config combined with endpoint overlays", func(t *testing.T) {
		g := gomega.NewWithT(t)
		rc := &konfluxv1alpha1.RuntimeConfigSpec{
			ChatBot: &konfluxv1alpha1.ChatBotConfig{Enabled: ptr.To(true)},
		}
		spec := &konfluxv1alpha1.ProxyDeploymentSpec{
			Endpoints: &konfluxv1alpha1.ProxyEndpointsSpec{
				Kite: &konfluxv1alpha1.KiteEndpointSpec{EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: true}},
			},
		}

		deployment := getUIDeployment(t, proxyDeploymentName)
		overlay, err := buildProxyOverlay(spec, rc, "", "", false, buildOAuth2ProxyOptions(testEndpoint, false, nil)...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		err = overlay.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
		g.Expect(initContainer).NotTo(gomega.BeNil())
		envMap := envToMap(initContainer.Env)
		g.Expect(envMap).To(gomega.HaveKeyWithValue("RUNTIME_CHAT_BOT_ENABLED", "true"))
		g.Expect(envMap).To(gomega.HaveKeyWithValue("KITE_ENABLED", "true"))
	})
}

func TestDexReferencedSecretKeys(t *testing.T) {
	t.Run("nil spec returns base CLIENT_SECRET pointing to oauth2-proxy-client-secret", func(t *testing.T) {
		g := gomega.NewWithT(t)
		refs := dexReferencedSecretKeys(nil)
		g.Expect(refs).To(gomega.Equal([]dexSecretKeyRef{
			{Name: oauth2ProxyClientSecretName, Key: "client-secret"},
		}))
	})

	t.Run("appends custom user env vars with secretKeyRef", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.DexDeploymentSpec{
			Dex: &konfluxv1alpha1.ContainerSpec{
				Env: []corev1.EnvVar{
					{
						Name: "GITHUB_CLIENT_SECRET",
						ValueFrom: &corev1.EnvVarSource{
							SecretKeyRef: &corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: "github-client"},
								Key:                  "clientSecret",
							},
						},
					},
					{
						Name:  "PLAIN_ENV",
						Value: "plain-val",
					},
				},
			},
		}

		refs := dexReferencedSecretKeys(spec)
		g.Expect(refs).To(gomega.ConsistOf(
			dexSecretKeyRef{Name: oauth2ProxyClientSecretName, Key: "client-secret"},
			dexSecretKeyRef{Name: "github-client", Key: "clientSecret"},
		))
	})

	t.Run("overrides CLIENT_SECRET when user provides matching env var name", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.DexDeploymentSpec{
			Dex: &konfluxv1alpha1.ContainerSpec{
				Env: []corev1.EnvVar{
					{
						Name: "CLIENT_SECRET",
						ValueFrom: &corev1.EnvVarSource{
							SecretKeyRef: &corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: "custom-oauth2-secret"},
								Key:                  "my-key",
							},
						},
					},
				},
			},
		}

		refs := dexReferencedSecretKeys(spec)
		g.Expect(refs).To(gomega.Equal([]dexSecretKeyRef{
			{Name: "custom-oauth2-secret", Key: "my-key"},
		}))
	})

	t.Run("deduplicates identical secret key references", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.DexDeploymentSpec{
			Dex: &konfluxv1alpha1.ContainerSpec{
				Env: []corev1.EnvVar{
					{
						Name: "VAR_A",
						ValueFrom: &corev1.EnvVarSource{
							SecretKeyRef: &corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: "shared-secret"},
								Key:                  "key1",
							},
						},
					},
					{
						Name: "VAR_B",
						ValueFrom: &corev1.EnvVarSource{
							SecretKeyRef: &corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: "shared-secret"},
								Key:                  "key1",
							},
						},
					},
				},
			},
		}

		refs := dexReferencedSecretKeys(spec)
		g.Expect(refs).To(gomega.ConsistOf(
			dexSecretKeyRef{Name: oauth2ProxyClientSecretName, Key: "client-secret"},
			dexSecretKeyRef{Name: "shared-secret", Key: "key1"},
		))
	})

	t.Run("ignores empty secret name or key and allows overriding CLIENT_SECRET to plain value", func(t *testing.T) {
		g := gomega.NewWithT(t)
		spec := &konfluxv1alpha1.DexDeploymentSpec{
			Dex: &konfluxv1alpha1.ContainerSpec{
				Env: []corev1.EnvVar{
					{Name: "CLIENT_SECRET", Value: "plain-secret"},
					{
						Name: "EMPTY_NAME",
						ValueFrom: &corev1.EnvVarSource{
							SecretKeyRef: &corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: ""},
								Key:                  "k",
							},
						},
					},
					{
						Name: "EMPTY_KEY",
						ValueFrom: &corev1.EnvVarSource{
							SecretKeyRef: &corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: "s"},
								Key:                  "",
							},
						},
					},
				},
			},
		}

		g.Expect(dexReferencedSecretKeys(spec)).To(gomega.BeEmpty())
	})
}

func TestDexSecretHashForApply(t *testing.T) {
	newScheme := func(t *testing.T) *runtime.Scheme {
		t.Helper()
		s := runtime.NewScheme()
		g := gomega.NewWithT(t)
		g.Expect(corev1.AddToScheme(s)).To(gomega.Succeed())
		g.Expect(konfluxv1alpha1.AddToScheme(s)).To(gomega.Succeed())
		return s
	}

	t.Run("returns empty hash when no secret refs exist", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := &konfluxv1alpha1.KonfluxUI{
			Spec: konfluxv1alpha1.KonfluxUISpec{
				Dex: &konfluxv1alpha1.DexDeploymentSpec{
					Dex: &konfluxv1alpha1.ContainerSpec{
						Env: []corev1.EnvVar{{Name: "CLIENT_SECRET", Value: "literal"}},
					},
				},
			},
		}
		r := &KonfluxUIReconciler{Client: fake.NewClientBuilder().WithScheme(newScheme(t)).Build()}
		hash, err := r.dexSecretHashForApply(context.Background(), ui, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(hash).To(gomega.BeEmpty())
	})

	t.Run("uses carried oauth2-proxy-client-secret data without reading cluster", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := &konfluxv1alpha1.KonfluxUI{}
		r := &KonfluxUIReconciler{
			Client: fake.NewClientBuilder().WithScheme(newScheme(t)).
				WithInterceptorFuncs(interceptor.Funcs{
					Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
						return errors.New("unexpected Get call")
					},
				}).Build(),
		}
		hash, err := r.dexSecretHashForApply(context.Background(), ui, map[string][]byte{
			"client-secret": []byte("carried-val"),
		})
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(hash).To(gomega.Equal(contenthash.Map(map[string]string{
			oauth2ProxyClientSecretName + "/client-secret": "carried-val",
		})))
	})

	t.Run("falls back to Get and reads StringData when Data key is absent", func(t *testing.T) {
		g := gomega.NewWithT(t)
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: oauth2ProxyClientSecretName, Namespace: uiNamespace},
			StringData: map[string]string{"client-secret": "string-val"},
		}
		ui := &konfluxv1alpha1.KonfluxUI{}
		r := &KonfluxUIReconciler{
			Client: fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(secret).Build(),
		}
		hash, err := r.dexSecretHashForApply(context.Background(), ui, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(hash).To(gomega.Equal(contenthash.Map(map[string]string{
			oauth2ProxyClientSecretName + "/client-secret": "string-val",
		})))
	})

	t.Run("returns empty hash when referenced secrets are missing", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := &konfluxv1alpha1.KonfluxUI{}
		r := &KonfluxUIReconciler{
			Client: fake.NewClientBuilder().WithScheme(newScheme(t)).Build(),
		}
		hash, err := r.dexSecretHashForApply(context.Background(), ui, nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(hash).To(gomega.BeEmpty())
	})

	t.Run("returns error on non-NotFound Get failure", func(t *testing.T) {
		g := gomega.NewWithT(t)
		getErr := errors.New("boom")
		ui := &konfluxv1alpha1.KonfluxUI{}
		r := &KonfluxUIReconciler{
			Client: fake.NewClientBuilder().WithScheme(newScheme(t)).
				WithInterceptorFuncs(interceptor.Funcs{
					Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
						return getErr
					},
				}).Build(),
		}
		hash, err := r.dexSecretHashForApply(context.Background(), ui, nil)
		g.Expect(errors.Is(err, getErr)).To(gomega.BeTrue())
		g.Expect(hash).To(gomega.BeEmpty())
	})
}

func TestMapDexSecretToUI(t *testing.T) {
	newScheme := func(t *testing.T) *runtime.Scheme {
		t.Helper()
		s := runtime.NewScheme()
		g := gomega.NewWithT(t)
		g.Expect(corev1.AddToScheme(s)).To(gomega.Succeed())
		g.Expect(konfluxv1alpha1.AddToScheme(s)).To(gomega.Succeed())
		return s
	}

	wantReq := []ctrl.Request{{NamespacedName: client.ObjectKey{Name: CRName}}}

	t.Run("ignores secrets outside ui namespace", func(t *testing.T) {
		g := gomega.NewWithT(t)
		r := &KonfluxUIReconciler{Client: fake.NewClientBuilder().WithScheme(newScheme(t)).Build()}
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: oauth2ProxyClientSecretName, Namespace: "other-ns"}}
		g.Expect(r.mapDexSecretToUI(context.Background(), sec)).To(gomega.BeNil())
	})

	t.Run("enqueues oauth2-proxy-client-secret directly", func(t *testing.T) {
		g := gomega.NewWithT(t)
		r := &KonfluxUIReconciler{Client: fake.NewClientBuilder().WithScheme(newScheme(t)).Build()}
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: oauth2ProxyClientSecretName, Namespace: uiNamespace}}
		g.Expect(r.mapDexSecretToUI(context.Background(), sec)).To(gomega.Equal(wantReq))
	})

	t.Run("returns nil when KonfluxUI CR is not found", func(t *testing.T) {
		g := gomega.NewWithT(t)
		r := &KonfluxUIReconciler{Client: fake.NewClientBuilder().WithScheme(newScheme(t)).Build()}
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "connector-secret", Namespace: uiNamespace}}
		g.Expect(r.mapDexSecretToUI(context.Background(), sec)).To(gomega.BeNil())
	})

	t.Run("enqueues on transient Get error so event is not dropped", func(t *testing.T) {
		g := gomega.NewWithT(t)
		r := &KonfluxUIReconciler{
			Client: fake.NewClientBuilder().WithScheme(newScheme(t)).
				WithInterceptorFuncs(interceptor.Funcs{
					Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
						return errors.New("transient error")
					},
				}).Build(),
		}
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "connector-secret", Namespace: uiNamespace}}
		g.Expect(r.mapDexSecretToUI(context.Background(), sec)).To(gomega.Equal(wantReq))
	})

	t.Run("enqueues when secret is referenced by spec.dex.dex.env", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ui := &konfluxv1alpha1.KonfluxUI{
			ObjectMeta: metav1.ObjectMeta{Name: CRName},
			Spec: konfluxv1alpha1.KonfluxUISpec{
				Dex: &konfluxv1alpha1.DexDeploymentSpec{
					Dex: &konfluxv1alpha1.ContainerSpec{
						Env: []corev1.EnvVar{{
							Name: "GITHUB_SECRET",
							ValueFrom: &corev1.EnvVarSource{
								SecretKeyRef: &corev1.SecretKeySelector{
									LocalObjectReference: corev1.LocalObjectReference{Name: "connector-secret"},
									Key:                  "clientSecret",
								},
							},
						}},
					},
				},
			},
		}
		r := &KonfluxUIReconciler{
			Client: fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(ui).Build(),
		}
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "connector-secret", Namespace: uiNamespace}}
		g.Expect(r.mapDexSecretToUI(context.Background(), sec)).To(gomega.Equal(wantReq))

		other := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "other-secret", Namespace: uiNamespace}}
		g.Expect(r.mapDexSecretToUI(context.Background(), other)).To(gomega.BeNil())
	})
}

func applyContainerOpts(opts []customization.ContainerOption) *corev1.Container {
	c := &corev1.Container{}
	for _, opt := range opts {
		opt(c, customization.DeploymentContext{})
	}
	return c
}

func envToMap(envVars []corev1.EnvVar) map[string]string {
	m := make(map[string]string, len(envVars))
	for _, e := range envVars {
		m[e.Name] = e.Value
	}
	return m
}
