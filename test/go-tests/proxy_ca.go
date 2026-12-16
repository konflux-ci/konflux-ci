package go_tests

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"strings"
	"time"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	appsv1 "k8s.io/api/apps/v1"
)

const (
	// Label for CR-mutating KubeArchive dedicated-CA specs. Opt-in via
	// KONFLUX_PROXY_TEST_KUBEARCHIVE_CA=true (GHA Kind e2e sets this). Off by
	// default so Tekton Kind (operator not live during tests) does not run it.
	proxyKubeArchiveCALabel = "proxy-kubearchive-ca"

	envProxyTestKubeArchiveCA = "KONFLUX_PROXY_TEST_KUBEARCHIVE_CA"

	// GenerateName prefix so each run owns a unique Secret and cleanup cannot
	// delete a fixture another process created under a fixed name.
	kubeArchiveCASecretNamePrefix = "e2e-kubearchive-ca-"
	kubeArchiveCASecretKey        = "ca.crt"
	kubeArchiveCAConfigMapName    = "kubearchive-ca-bundle"
	kubeArchiveCAConfigMapKey     = "ca-bundle.crt"
	kubeArchiveCAHashAnnotation   = "konflux.konflux-ci.dev/kubearchive-ca-hash"
	kubeArchiveCAPathEnv          = "KUBEARCHIVE_CA_PATH"
	kubeArchiveCAPath             = "/mnt/kubearchive-ca/ca-bundle.crt"
	proxyDeploymentName           = "proxy"
	generateProxyConfigContainer  = "generate-proxy-config"
	// generate-proxy-config.sh log lines for the KubeArchive trust selection.
	// reverse-proxy is distroless (no cat/ls), so e2e asserts via init logs.
	kubeArchiveTLSLogDisabled    = "kubearchive TLS: verification disabled (no configured CA bundle or service CA)"
	kubeArchiveTLSLogDedicated   = "kubearchive TLS: cert-manager CA"
	kubeArchiveCARolloutTimeout  = 5 * time.Minute
	kubeArchiveCARolloutInterval = 2 * time.Second
	// Per-attempt bound so a hung kubectl logs cannot outlive Eventually.
	kubeArchiveCALogFetchTimeout = 15 * time.Second
)

// proxyKubeArchiveCATestsEnabled reports whether KubeArchive dedicated-CA specs
// should run. Opt-in only: set KONFLUX_PROXY_TEST_KUBEARCHIVE_CA=true (GHA Kind
// e2e). Default off — Tekton Kind has no live UI reconciler during tests, so
// caBundleSecretRef patches would hang waiting for kubearchive-ca-bundle.
func proxyKubeArchiveCATestsEnabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(envProxyTestKubeArchiveCA)), "true")
}

// mintProxyTestCAPEM returns a PEM-encoded self-signed CA certificate.
// The UI controller rejects bundles that are not IsCA.
func mintProxyTestCAPEM() ([]byte, error) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

func ensureKubeArchiveEndpoint(konflux *konfluxv1alpha1.Konflux) {
	if konflux.Spec.KonfluxUI == nil {
		konflux.Spec.KonfluxUI = &konfluxv1alpha1.KonfluxUIConfig{}
	}
	if konflux.Spec.KonfluxUI.Spec == nil {
		konflux.Spec.KonfluxUI.Spec = &konfluxv1alpha1.KonfluxUIConfigSpec{}
	}
	if konflux.Spec.KonfluxUI.Spec.Proxy == nil {
		proxy := konflux.Spec.KonfluxUI.Spec.GetProxy()
		konflux.Spec.KonfluxUI.Spec.Proxy = &proxy
	}
	proxy := konflux.Spec.KonfluxUI.Spec.Proxy
	if proxy.Endpoints == nil {
		proxy.Endpoints = &konfluxv1alpha1.ProxyEndpointsSpec{}
	}
	if proxy.Endpoints.KubeArchive == nil {
		proxy.Endpoints.KubeArchive = &konfluxv1alpha1.KubeArchiveEndpointSpec{}
	}
}

func initContainerEnvValue(deployment *appsv1.Deployment, containerName, envName string) (string, bool) {
	container := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, containerName)
	if container == nil {
		return "", false
	}
	for _, env := range container.Env {
		if env.Name == envName {
			return env.Value, true
		}
	}
	return "", false
}

// kubectlProxyInitLogs returns logs from the generate-proxy-config init container
// on the current proxy Deployment pod. Each call is bounded so a stalled kubectl
// cannot block an Eventually poll past kubeArchiveCALogFetchTimeout.
func kubectlProxyInitLogs(ctx context.Context, namespace string) (string, error) {
	cli, err := lookPathKubectl()
	if err != nil {
		return "", err
	}
	attemptCtx, cancel := context.WithTimeout(ctx, kubeArchiveCALogFetchTimeout)
	defer cancel()
	cmd := exec.CommandContext(attemptCtx, cli, "logs", "-n", namespace,
		"deploy/"+proxyDeploymentName, "-c", generateProxyConfigContainer)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func lookPathKubectl() (string, error) {
	if p, err := exec.LookPath("kubectl"); err == nil {
		return p, nil
	}
	if p, err := exec.LookPath("oc"); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("kubectl or oc not found in PATH")
}

// kubeArchiveCABundleSecretRefClearPatch removes caBundleSecretRef via merge-patch
// null so omitempty does not leave a stale value on the CR.
func kubeArchiveCABundleSecretRefClearPatch() []byte {
	return []byte(`{"spec":{"ui":{"spec":{"proxy":{"endpoints":{"kubearchive":{"caBundleSecretRef":null}}}}}}}`)
}
