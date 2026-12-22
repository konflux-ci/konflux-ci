package go_tests

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"strconv"

	"path/filepath"
	"runtime"
	"time"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	// renovate: datasource=docker depName=registry.access.redhat.com/ubi10/go-toolset
	echoServerImage = "registry.access.redhat.com/ubi10/go-toolset@sha256:8c20dd970c1cfe82482b4ff29519a322a43739ef06d533ea5ceb11a6eb2b9cbe"

	echoConfigMapName        = "echo-server-src"
	defaultEchoDeployTimeout = 300 * time.Second
	echoDeployInterval       = 2 * time.Second

	watsonTestAPIKey    = "test-api-key"
	watsonSecretName    = "watson-config"
	watsonEchoNamespace = "test-echo-watson"

	proxyNamespace = "konflux-ui"

	// servingCertVolumeName is the TLS volume name for echo pods.
	// Kind + endpoint caBundleSecretRef → konflux-ca-secret: required konflux-issuer leaf.
	// Otherwise on OpenShift the service-ca-operator fills the Secret via the
	// serving-cert annotation; on Kind without that ref the mount stays optional
	// and echo self-signs if the Secret is absent.
	servingCertVolumeName = "serving-cert"
	servingCertMountPath  = "/tls"

	// openShiftServingCertAnnotation triggers the service-ca-operator to generate
	// a TLS Secret for the annotated Service.
	openShiftServingCertAnnotation = "service.beta.openshift.io/serving-cert-secret-name"
)

type endpointTestMode string

const (
	modeEcho endpointTestMode = "echo"
	modeReal endpointTestMode = "real"
	modeSkip endpointTestMode = "skip"
)

type endpointModes struct {
	Kite        endpointTestMode
	KubeArchive endpointTestMode
	Watson      endpointTestMode
}

type echoInstance struct {
	endpointName   string
	mode           *endpointTestMode
	BasePath       string
	Namespace      string
	DeploymentName string
	ServiceName    string
	ServicePort    int32
	ContainerPort  int32
	isEnabled      func(*konfluxv1alpha1.ProxyEndpointsSpec) bool
}

var epModes endpointModes

var kiteEndpoint = echoInstance{
	endpointName:   "kite",
	mode:           &epModes.Kite,
	BasePath:       "/api/k8s/plugins/kite/",
	Namespace:      "konflux-kite",
	DeploymentName: "konflux-kite",
	ServiceName:    "konflux-kite",
	ServicePort:    443,
	ContainerPort:  8443,
	isEnabled:      func(ep *konfluxv1alpha1.ProxyEndpointsSpec) bool { return ep.Kite != nil && ep.Kite.Enabled },
}

var kubearchiveEndpoint = echoInstance{
	endpointName:   "kubearchive",
	mode:           &epModes.KubeArchive,
	BasePath:       "/api/k8s/plugins/kubearchive/",
	Namespace:      "product-kubearchive",
	DeploymentName: "kubearchive-api-server",
	ServiceName:    "kubearchive-api-server",
	ServicePort:    8081,
	ContainerPort:  8081,
	isEnabled: func(ep *konfluxv1alpha1.ProxyEndpointsSpec) bool {
		return ep.KubeArchive != nil && ep.KubeArchive.Enabled
	},
}

var watsonEndpoint = echoInstance{
	endpointName:   "watson",
	mode:           &epModes.Watson,
	BasePath:       "/api/chatbot/",
	Namespace:      watsonEchoNamespace,
	DeploymentName: "echo-watson",
	ServiceName:    "echo-watson",
	ServicePort:    443,
	ContainerPort:  8443,
	isEnabled:      func(ep *konfluxv1alpha1.ProxyEndpointsSpec) bool { return ep.Watson != nil && ep.Watson.Enabled },
}

var echoInstances = []*echoInstance{&kiteEndpoint, &kubearchiveEndpoint, &watsonEndpoint}

// getEchoDeployTimeout returns the timeout for waiting on echo-server
// deployments to become ready. If the ECHO_DEPLOY_TIMEOUT environment
// variable is set to a positive integer (seconds), that value is used;
// otherwise the default (300s) applies.
func getEchoDeployTimeout() time.Duration {
	if v := os.Getenv("ECHO_DEPLOY_TIMEOUT"); v != "" {
		if sec, err := strconv.Atoi(v); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return defaultEchoDeployTimeout
}

func readEchoServerSource() string {
	_, thisFile, _, ok := runtime.Caller(0)
	Expect(ok).To(BeTrue(), "failed to resolve caller path")

	srcPath := filepath.Join(filepath.Dir(thisFile), "..", "echo-server", "main.go")
	data, err := os.ReadFile(srcPath)
	Expect(err).NotTo(HaveOccurred(), "failed to read echo-server/main.go from %s", srcPath)
	return string(data)
}

func resolveEndpoints(k *konfluxv1alpha1.Konflux) *konfluxv1alpha1.ProxyEndpointsSpec {
	if k.Spec.KonfluxUI == nil || k.Spec.KonfluxUI.Spec == nil {
		return nil
	}
	return k.Spec.KonfluxUI.Spec.GetProxy().Endpoints
}

// endpointSelectsKonfluxCA reports whether the live CR asks the proxy to trust
// cert-manager/konflux-ca-secret for this endpoint (konflux-issuer leaves).
func endpointSelectsKonfluxCA(ep *konfluxv1alpha1.ProxyEndpointsSpec, endpointName string) bool {
	if ep == nil {
		return false
	}
	var ref *konfluxv1alpha1.CABundleSecretReference
	switch endpointName {
	case "kite":
		if ep.Kite != nil {
			ref = ep.Kite.CABundleSecretRef
		}
	case "kubearchive":
		if ep.KubeArchive != nil {
			ref = ep.KubeArchive.CABundleSecretRef
		}
	default:
		return false
	}
	return ref != nil &&
		ref.Namespace == e2eSampleCABundleNamespace &&
		ref.Name == e2eSampleCABundleName &&
		ref.Key == e2eSampleCABundleKey
}

func setupEndpoints(ctx context.Context, cl crclient.Client, ep *konfluxv1alpha1.ProxyEndpointsSpec) {
	src := readEchoServerSource()

	for _, inst := range echoInstances {
		if ep == nil || !inst.isEnabled(ep) {
			*inst.mode = modeSkip
			By(fmt.Sprintf("Skipping %s endpoint (not enabled in Konflux CR)", inst.endpointName))
			continue
		}

		realDeploy := &appsv1.Deployment{}
		err := cl.Get(ctx, crclient.ObjectKey{
			Namespace: inst.Namespace,
			Name:      inst.DeploymentName,
		}, realDeploy)
		if err == nil {
			*inst.mode = modeReal
			By(fmt.Sprintf("Using real %s service at %s/%s", inst.endpointName, inst.Namespace, inst.DeploymentName))
			continue
		}
		Expect(apierrors.IsNotFound(err)).To(BeTrue(),
			"unexpected error checking for real %s deployment: %v", inst.endpointName, err)

		*inst.mode = modeEcho
		By(fmt.Sprintf("Deploying echo server for %s in %s/%s", inst.endpointName, inst.Namespace, inst.DeploymentName))

		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: inst.Namespace}}
		Expect(cl.Create(ctx, ns)).To(Or(Succeed(), MatchError(ContainSubstring("already exists"))))

		// Kind only: when this endpoint's caBundleSecretRef is konflux-ca-secret,
		// issue a matching konflux-issuer leaf (required mount). Unset ref →
		// proxy skip-verifies and echo may self-sign. OpenShift without a
		// dedicated CA uses the serving-cert annotation path below instead.
		useKonfluxIssuerTLS := !clusterIsOpenShift() && endpointSelectsKonfluxCA(ep, inst.endpointName)
		if useKonfluxIssuerTLS {
			ensureEchoKonfluxIssuerTLS(ctx, cl, inst)
		}

		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      echoConfigMapName,
				Namespace: inst.Namespace,
			},
			Data: map[string]string{"main.go": src},
		}
		Expect(cl.Create(ctx, cm)).To(Or(Succeed(), MatchError(ContainSubstring("already exists"))))

		portEnv := fmt.Sprintf("%d", inst.ContainerPort)
		tlsSecretName := inst.ServiceName + "-tls"
		// Kind + konflux-issuer: require the Secret so a missing leaf fails
		// scheduling instead of silent self-signed fallback.
		tlsSecretOptional := ptr.To(!useKonfluxIssuerTLS)

		deploy := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      inst.DeploymentName,
				Namespace: inst.Namespace,
			},
			Spec: appsv1.DeploymentSpec{
				Replicas: ptr.To(int32(1)),
				Selector: &metav1.LabelSelector{
					MatchLabels: map[string]string{"app": inst.DeploymentName},
				},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{
						Labels: map[string]string{"app": inst.DeploymentName},
					},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name:    "echo",
							Image:   echoServerImage,
							Command: []string{"go", "run", "/src/main.go"},
							Env: []corev1.EnvVar{
								{Name: "PORT", Value: portEnv},
								{Name: "GOCACHE", Value: "/tmp/go-cache"},
							},
							Ports: []corev1.ContainerPort{{
								ContainerPort: inst.ContainerPort,
								Protocol:      corev1.ProtocolTCP,
							}},
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("200m"),
									corev1.ResourceMemory: resource.MustParse("256Mi"),
								},
							},
							ReadinessProbe: &corev1.Probe{
								ProbeHandler: corev1.ProbeHandler{
									TCPSocket: &corev1.TCPSocketAction{
										Port: intstr.FromInt32(inst.ContainerPort),
									},
								},
								InitialDelaySeconds: 60,
								PeriodSeconds:       5,
							},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "echo-src",
									MountPath: "/src",
									ReadOnly:  true,
								},
								{
									Name:      servingCertVolumeName,
									MountPath: servingCertMountPath,
									ReadOnly:  true,
								},
							},
						}},
						Volumes: []corev1.Volume{
							{
								Name: "echo-src",
								VolumeSource: corev1.VolumeSource{
									ConfigMap: &corev1.ConfigMapVolumeSource{
										LocalObjectReference: corev1.LocalObjectReference{
											Name: echoConfigMapName,
										},
									},
								},
							},
							{
								Name: servingCertVolumeName,
								VolumeSource: corev1.VolumeSource{
									Secret: &corev1.SecretVolumeSource{
										SecretName: tlsSecretName,
										Optional:   tlsSecretOptional,
									},
								},
							},
						},
					},
				},
			},
		}
		Expect(cl.Create(ctx, deploy)).To(Or(Succeed(), MatchError(ContainSubstring("already exists"))))

		svcAnnotations := map[string]string{}
		if !useKonfluxIssuerTLS {
			// OpenShift (and Watson on Kind): service-CA annotation or self-signed fallback.
			svcAnnotations[openShiftServingCertAnnotation] = tlsSecretName
		}
		svc := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:        inst.ServiceName,
				Namespace:   inst.Namespace,
				Annotations: svcAnnotations,
			},
			Spec: corev1.ServiceSpec{
				Selector: map[string]string{"app": inst.DeploymentName},
				Ports: []corev1.ServicePort{{
					Port:       inst.ServicePort,
					TargetPort: intstr.FromInt32(inst.ContainerPort),
					Protocol:   corev1.ProtocolTCP,
				}},
			},
		}
		Expect(cl.Create(ctx, svc)).To(Or(Succeed(), MatchError(ContainSubstring("already exists"))))
	}

	if epModes.Watson == modeEcho {
		By("Creating watson-config secret")
		watsonBasicAuth := base64.StdEncoding.EncodeToString([]byte("apikey:" + watsonTestAPIKey))
		watsonSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      watsonSecretName,
				Namespace: proxyNamespace,
			},
			StringData: map[string]string{
				"API_KEY": watsonBasicAuth,
			},
		}
		Expect(cl.Create(ctx, watsonSecret)).To(Or(Succeed(), MatchError(ContainSubstring("already exists"))))
	}

	By("Waiting for echo server deployments to be ready")
	for _, inst := range echoInstances {
		if *inst.mode != modeEcho {
			continue
		}
		Eventually(func(g Gomega) {
			deploy := &appsv1.Deployment{}
			g.Expect(cl.Get(ctx, crclient.ObjectKey{
				Namespace: inst.Namespace,
				Name:      inst.DeploymentName,
			}, deploy)).To(Succeed())
			g.Expect(deploy.Status.AvailableReplicas).To(BeNumerically(">=", 1),
				"echo server %s/%s not ready", inst.Namespace, inst.DeploymentName)
		}).WithTimeout(getEchoDeployTimeout()).WithPolling(echoDeployInterval).Should(Succeed())
	}
}

func cleanupEchoServers(ctx context.Context, cl crclient.Client) {
	for _, inst := range echoInstances {
		if *inst.mode != modeEcho {
			continue
		}
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: inst.Namespace}}
		_ = cl.Delete(ctx, ns)
	}

	if epModes.Watson == modeEcho {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      watsonSecretName,
				Namespace: proxyNamespace,
			},
		}
		_ = cl.Delete(ctx, secret)
	}
}
