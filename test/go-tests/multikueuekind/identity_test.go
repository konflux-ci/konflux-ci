package multikueuekind

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	pipelinev1 "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"knative.dev/pkg/apis"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Manifest-list digest of registry.access.redhat.com/ubi9/ubi:9.7 (multi-arch).
// The integration step uses python3 from this image and the Job it creates
// reuses the same digest so the spoke does not pull a second image.
const identityStepImage = "registry.access.redhat.com/ubi9/ubi@sha256:e9a31af6530caffa3551f266c51a0d43b602e8f76a0dc12826dbeebceb487c92"

const integrationJobScript = `#!/bin/sh
set -eu
python3 - <<'PY'
import json, os, ssl, time, urllib.error, urllib.request
ns = os.environ["POD_NAMESPACE"]
image = os.environ["JOB_IMAGE"]
job_name = os.environ["JOB_NAME"]
token = open("/var/run/secrets/kubernetes.io/serviceaccount/token", encoding="utf-8").read().strip()
ctx = ssl.create_default_context(cafile="/var/run/secrets/kubernetes.io/serviceaccount/ca.crt")
base = "https://kubernetes.default.svc"

def call(method, path, body=None):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(base + path, data=data, method=method)
    req.add_header("Authorization", "Bearer " + token)
    if data is not None:
        req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, context=ctx, timeout=30) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as exc:
        payload = exc.read()
        if exc.code == 409 and method == "POST":
            return exc.code, payload
        raise SystemExit(f"{method} {path} -> {exc.code}: {payload[:500]!r}")

job = {
    "apiVersion": "batch/v1",
    "kind": "Job",
    "metadata": {"name": job_name, "namespace": ns},
    "spec": {
        "backoffLimit": 0,
        "template": {
            "spec": {
                "restartPolicy": "Never",
                "containers": [{
                    "name": "c",
                    "image": image,
                    "command": ["/bin/sh", "-c", "echo runner-job-ok"],
                }],
            }
        },
    },
}
call("POST", f"/apis/batch/v1/namespaces/{ns}/jobs", job)
pod = ""
for _ in range(150):
    _, raw = call("GET", f"/api/v1/namespaces/{ns}/pods?labelSelector=job-name%3D{job_name}")
    items = json.loads(raw).get("items") or []
    if items:
        phase = items[0].get("status", {}).get("phase")
        if phase == "Succeeded":
            pod = items[0]["metadata"]["name"]
            break
        if phase == "Failed":
            raise SystemExit("job pod failed: " + json.dumps(items[0].get("status")))
    time.sleep(2)
if not pod:
    raise SystemExit("job pod did not succeed")
_, raw = call("GET", f"/api/v1/namespaces/{ns}/pods/{pod}/log")
text = raw.decode()
print(text)
if "runner-job-ok" not in text:
    raise SystemExit("pod log missing runner-job-ok")
PY
`

var _ = Describe("pipeline identities", Ordered, func() {
	var tenantNS string

	BeforeAll(func(ctx context.Context) {
		for _, s := range spokes {
			expectRunnerClusterRoles(s)
		}

		tenantNS = uniqueTenantSyncNS()
		createHubTenantNamespace(ctx, tenantNS)
		createHubLocalQueue(ctx, tenantNS, tenantSyncTestLocalQueue)
		createHubPipelineIdentities(ctx, tenantNS)
	})

	It("copies runner identities to claimed spoke namespaces", func(ctx context.Context) {

		By("waiting for the CronJob to copy pipeline identities")
		waitManagedNamespaceAndLocalQueue(ctx, tenantNS, tenantSyncTestLocalQueue)
		Eventually(func(g Gomega) {
			for _, s := range spokes {
				assertSyncedIdentities(g, s.client, tenantNS)
			}
		}).WithTimeout(tenantSyncScheduleWait).WithPolling(5 * time.Second).Should(Succeed())

	})

	It("updates already-synced identities after hub drift", func(ctx context.Context) {
		By("patching an already-synced ServiceAccount and RoleBinding")
		driftHubIdentities(ctx, tenantNS)
		Eventually(func(g Gomega) {
			for _, s := range spokes {
				assertDriftedIdentities(g, s.client, tenantNS)
			}
		}).WithTimeout(tenantSyncScheduleWait).WithPolling(5 * time.Second).Should(Succeed())
		for _, s := range spokes {
			expectTenantSyncDenied(s, tenantNS)
		}

	})

	It("removes hub-deleted ServiceAccounts while preserving other managed identities", func(ctx context.Context) {
		By("deleting a build ServiceAccount on the hub removes only that spoke copy")
		Expect(hubClient.Delete(ctx, &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{Name: "build-pipeline-gc", Namespace: tenantNS},
		})).To(Succeed())
		Eventually(func(g Gomega) {
			for _, s := range spokes {
				err := s.client.Get(ctx, types.NamespacedName{Name: "build-pipeline-gc", Namespace: tenantNS}, &corev1.ServiceAccount{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "spoke %s still has build-pipeline-gc: %v", s.name, err)
				g.Expect(s.client.Get(ctx, types.NamespacedName{
					Name: "build-pipeline-comp", Namespace: tenantNS,
				}, &corev1.ServiceAccount{})).To(Succeed(), "spoke %s", s.name)
			}
		}).WithTimeout(tenantSyncScheduleWait).WithPolling(5 * time.Second).Should(Succeed())

	})

	It("dispatches build and integration PipelineRuns using the copied identities", func(ctx context.Context) {
		// Kind binds ClusterRole multikueue-sa-workload only in multikueue-smoke.
		// This tenant namespace needs the same binding or MultiKueue cannot
		// create the remote Workload. Tenant-sync does not copy it.
		By("binding the MultiKueue worker into the spoke tenant namespace")
		grantSpokeMultiKueueWorkload(tenantNS)

		By("dispatching a build PipelineRun with a per-task ServiceAccount override")
		buildPR := newBuildIdentityPipelineRun(tenantNS)
		Expect(hubClient.Create(ctx, buildPR)).To(Succeed())
		buildName := buildPR.Name
		DeferCleanup(func(ctx context.Context) {
			Expect(crclient.IgnoreNotFound(hubClient.Delete(ctx, &pipelinev1.PipelineRun{
				ObjectMeta: metav1.ObjectMeta{Name: buildName, Namespace: tenantNS},
			}))).To(Succeed())
		})
		winner := waitPipelineRunOnOneSpoke(buildName, tenantNS)
		assertTaskPodServiceAccounts(winner, tenantNS, buildName, map[string]string{
			"default-task":  "build-pipeline-comp",
			"override-task": "build-pipeline-override",
		})
		expectBuildRunnerAccess(winner, tenantNS, "build-pipeline-comp")
		expectBuildRunnerAccess(winner, tenantNS, "build-pipeline-override")

		By("dispatching an integration PipelineRun that creates a Job and reads its pod log")
		intPR := newIntegrationIdentityPipelineRun(tenantNS)
		Expect(hubClient.Create(ctx, intPR)).To(Succeed())
		intName := intPR.Name
		DeferCleanup(func(ctx context.Context) {
			Expect(crclient.IgnoreNotFound(hubClient.Delete(ctx, &pipelinev1.PipelineRun{
				ObjectMeta: metav1.ObjectMeta{Name: intName, Namespace: tenantNS},
			}))).To(Succeed())
		})
		intWinner := waitPipelineRunOnOneSpoke(intName, tenantNS)
		assertTaskPodServiceAccounts(intWinner, tenantNS, intName, map[string]string{
			"create-job": tenantsync.IntegrationRunnerServiceAccountName,
		})
	})
})

const (
	multiKueueWorkerSANamespace = "kueue-system"
	multiKueueWorkerSAName      = "multikueue-sa"
	multiKueueWorkerClusterRole = "multikueue-sa-workload"
	multiKueueWorkerBindingName = "multikueue-sa-workload"
)

func grantSpokeMultiKueueWorkload(namespace string) {
	GinkgoHelper()
	for _, s := range spokes {
		binding := &rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{
				Name:      multiKueueWorkerBindingName,
				Namespace: namespace,
			},
			RoleRef: clusterRoleRef(multiKueueWorkerClusterRole),
			Subjects: []rbacv1.Subject{{
				Kind:      "ServiceAccount",
				Name:      multiKueueWorkerSAName,
				Namespace: multiKueueWorkerSANamespace,
			}},
		}
		Expect(s.client.Create(context.Background(), binding)).To(Succeed(), "spoke %s", s.name)
	}
}

func expectRunnerClusterRoles(s spokeTarget) {
	GinkgoHelper()
	for _, name := range []string{
		tenantsync.BuildRunnerClusterRoleName,
		tenantsync.IntegrationRunnerClusterRoleName,
		tenantsync.IntegrationRunnerJobsClusterRoleName,
	} {
		err := s.client.Get(context.Background(), types.NamespacedName{Name: name}, &rbacv1.ClusterRole{})
		Expect(err).NotTo(HaveOccurred(),
			"spoke %s is missing ClusterRole %s; apply the upstream runner ClusterRole before dispatch", s.name, name)
	}
}

func createHubPipelineIdentities(ctx context.Context, namespace string) {
	GinkgoHelper()
	objects := []crclient.Object{
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "build-pipeline-comp", Namespace: namespace}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "build-pipeline-override", Namespace: namespace}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "build-pipeline-gc", Namespace: namespace}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: tenantsync.IntegrationRunnerServiceAccountName, Namespace: namespace}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "release-pipeline", Namespace: namespace}},
		&rbacv1.Role{
			ObjectMeta: metav1.ObjectMeta{Name: tenantsync.IntegrationRunnerJobsRoleName, Namespace: namespace},
			Rules:      tenantsync.IntegrationRunnerJobRules(),
		},
		&rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "konflux-pipelines-runner-bindings", Namespace: namespace},
			RoleRef:    clusterRoleRef(tenantsync.BuildRunnerClusterRoleName),
			Subjects: []rbacv1.Subject{
				saSubject(namespace, "build-pipeline-comp"),
				saSubject(namespace, "build-pipeline-override"),
				saSubject(namespace, "build-pipeline-gc"),
			},
		},
		&rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: tenantsync.IntegrationRunnerServiceAccountName, Namespace: namespace},
			RoleRef:    clusterRoleRef(tenantsync.IntegrationRunnerClusterRoleName),
			Subjects:   []rbacv1.Subject{saSubject(namespace, tenantsync.IntegrationRunnerServiceAccountName)},
		},
		&rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: tenantsync.IntegrationRunnerJobsRoleName, Namespace: namespace},
			RoleRef:    roleRef(tenantsync.IntegrationRunnerJobsRoleName),
			Subjects:   []rbacv1.Subject{saSubject(namespace, tenantsync.IntegrationRunnerServiceAccountName)},
		},
		&rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "authenticated-konflux-maintainer", Namespace: namespace},
			RoleRef:    clusterRoleRef("konflux-maintainer-user-actions"),
			Subjects: []rbacv1.Subject{{
				Kind: "Group", Name: "system:authenticated", APIGroup: "rbac.authorization.k8s.io",
			}},
		},
	}
	for _, obj := range objects {
		Expect(hubClient.Create(ctx, obj)).To(Succeed(), "create %T %s", obj, obj.GetName())
	}
}

func saSubject(namespace, name string) rbacv1.Subject {
	return rbacv1.Subject{Kind: "ServiceAccount", Name: name, Namespace: namespace}
}

func clusterRoleRef(name string) rbacv1.RoleRef {
	return rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: name}
}

func roleRef(name string) rbacv1.RoleRef {
	return rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: name}
}

func assertSyncedIdentities(g Gomega, c crclient.Client, namespace string) {
	for _, name := range []string{"build-pipeline-comp", "build-pipeline-override", "build-pipeline-gc", tenantsync.IntegrationRunnerServiceAccountName} {
		sa := &corev1.ServiceAccount{}
		g.Expect(c.Get(context.Background(), types.NamespacedName{Name: name, Namespace: namespace}, sa)).To(Succeed(), name)
		g.Expect(sa.Annotations[tenantsync.AnnotationManagedBy]).To(Equal(tenantsync.ManagedByValue), name)
		g.Expect(sa.OwnerReferences).To(BeEmpty(), name)
	}
	err := c.Get(context.Background(), types.NamespacedName{Name: "release-pipeline", Namespace: namespace}, &corev1.ServiceAccount{})
	g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "release-pipeline copied: %v", err)
	err = c.Get(context.Background(), types.NamespacedName{Name: "authenticated-konflux-maintainer", Namespace: namespace}, &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "user RoleBinding copied: %v", err)

	def := &corev1.ServiceAccount{}
	g.Expect(c.Get(context.Background(), types.NamespacedName{Name: "default", Namespace: namespace}, def)).To(Succeed())
	g.Expect(def.Annotations[tenantsync.AnnotationManagedBy]).To(BeEmpty())

	binding := &rbacv1.RoleBinding{}
	g.Expect(c.Get(context.Background(), types.NamespacedName{Name: "konflux-pipelines-runner-bindings", Namespace: namespace}, binding)).To(Succeed())
	g.Expect(binding.RoleRef.Name).To(Equal(tenantsync.BuildRunnerClusterRoleName))
	g.Expect(binding.Annotations[tenantsync.AnnotationManagedBy]).To(Equal(tenantsync.ManagedByValue))

	err = c.Get(context.Background(), types.NamespacedName{Name: tenantsync.IntegrationRunnerJobsRoleName, Namespace: namespace}, &rbacv1.Role{})
	g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "hub Role copied: %v", err)
	jobs := &rbacv1.RoleBinding{}
	g.Expect(c.Get(context.Background(), types.NamespacedName{Name: tenantsync.IntegrationRunnerJobsRoleName, Namespace: namespace}, jobs)).To(Succeed())
	g.Expect(jobs.RoleRef.Kind).To(Equal("ClusterRole"))
	g.Expect(jobs.RoleRef.Name).To(Equal(tenantsync.IntegrationRunnerJobsClusterRoleName))
	g.Expect(c.Get(context.Background(), types.NamespacedName{Name: tenantsync.IntegrationRunnerServiceAccountName, Namespace: namespace}, &rbacv1.RoleBinding{})).To(Succeed())
}

func driftHubIdentities(ctx context.Context, namespace string) {
	GinkgoHelper()
	sa := &corev1.ServiceAccount{}
	Expect(hubClient.Get(ctx, types.NamespacedName{Name: "build-pipeline-comp", Namespace: namespace}, sa)).To(Succeed())
	if sa.Labels == nil {
		sa.Labels = map[string]string{}
	}
	sa.Labels["konflux.ci/drift"] = "yes"
	Expect(hubClient.Update(ctx, sa)).To(Succeed())

	binding := &rbacv1.RoleBinding{}
	Expect(hubClient.Get(ctx, types.NamespacedName{
		Name: "konflux-pipelines-runner-bindings", Namespace: namespace,
	}, binding)).To(Succeed())
	binding.Subjects = []rbacv1.Subject{
		saSubject(namespace, "build-pipeline-comp"),
		saSubject(namespace, "build-pipeline-override"),
	}
	Expect(hubClient.Update(ctx, binding)).To(Succeed())
}

func assertDriftedIdentities(g Gomega, c crclient.Client, namespace string) {
	sa := &corev1.ServiceAccount{}
	g.Expect(c.Get(context.Background(), types.NamespacedName{Name: "build-pipeline-comp", Namespace: namespace}, sa)).To(Succeed())
	g.Expect(sa.Labels).To(HaveKeyWithValue("konflux.ci/drift", "yes"))
	binding := &rbacv1.RoleBinding{}
	g.Expect(c.Get(context.Background(), types.NamespacedName{
		Name: "konflux-pipelines-runner-bindings", Namespace: namespace,
	}, binding)).To(Succeed())
	g.Expect(binding.Subjects).To(HaveLen(2))
}

func expectTenantSyncDenied(s spokeTarget, namespace string) {
	GinkgoHelper()
	for _, check := range []struct{ group, resource, verb string }{
		{group: "batch", resource: "jobs", verb: "create"},
		{group: "", resource: "pods", verb: "delete"},
		{group: "", resource: "pods/log", verb: "get"},
		{group: "rbac.authorization.k8s.io", resource: "roles", verb: "bind"},
	} {
		sar := &authzv1.SubjectAccessReview{
			Spec: authzv1.SubjectAccessReviewSpec{
				User: "system:serviceaccount:kueue-system:tenant-sync-sa",
				ResourceAttributes: &authzv1.ResourceAttributes{
					Namespace: namespace,
					Verb:      check.verb,
					Group:     check.group,
					Resource:  check.resource,
				},
			},
		}
		Expect(s.client.Create(context.Background(), sar)).To(Succeed(), "spoke %s", s.name)
		Expect(sar.Status.Allowed).To(BeFalse(),
			"spoke %s tenant-sync-sa %s %s/%s: %s", s.name, check.verb, check.group, check.resource, sar.Status.Reason)
	}
}

func newBuildIdentityPipelineRun(namespace string) *pipelinev1.PipelineRun {
	return &pipelinev1.PipelineRun{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "identity-build-", Namespace: namespace},
		Spec: pipelinev1.PipelineRunSpec{
			Timeouts: &pipelinev1.TimeoutFields{Pipeline: &metav1.Duration{Duration: 15 * time.Minute}},
			TaskRunTemplate: pipelinev1.PipelineTaskRunTemplate{
				ServiceAccountName: "build-pipeline-comp",
			},
			TaskRunSpecs: []pipelinev1.PipelineTaskRunSpec{{
				PipelineTaskName:   "override-task",
				ServiceAccountName: "build-pipeline-override",
			}},
			PipelineSpec: &pipelinev1.PipelineSpec{
				Tasks: []pipelinev1.PipelineTask{
					echoTask("default-task"),
					echoTask("override-task"),
				},
			},
		},
	}
}

func newIntegrationIdentityPipelineRun(namespace string) *pipelinev1.PipelineRun {
	return &pipelinev1.PipelineRun{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "identity-int-", Namespace: namespace},
		Spec: pipelinev1.PipelineRunSpec{
			Timeouts: &pipelinev1.TimeoutFields{Pipeline: &metav1.Duration{Duration: 15 * time.Minute}},
			TaskRunTemplate: pipelinev1.PipelineTaskRunTemplate{
				ServiceAccountName: tenantsync.IntegrationRunnerServiceAccountName,
			},
			PipelineSpec: &pipelinev1.PipelineSpec{
				Tasks: []pipelinev1.PipelineTask{{
					Name: "create-job",
					TaskSpec: &pipelinev1.EmbeddedTask{TaskSpec: pipelinev1.TaskSpec{
						Steps: []pipelinev1.Step{{
							Name:   "create-job",
							Image:  identityStepImage,
							Script: integrationJobScript,
							Env: []corev1.EnvVar{
								{Name: "POD_NAMESPACE", ValueFrom: &corev1.EnvVarSource{
									FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"},
								}},
								{Name: "JOB_IMAGE", Value: identityStepImage},
								{Name: "JOB_NAME", Value: "runner-job"},
							},
						}},
					}},
				}},
			},
		},
	}
}

func echoTask(name string) pipelinev1.PipelineTask {
	return pipelinev1.PipelineTask{
		Name: name,
		TaskSpec: &pipelinev1.EmbeddedTask{TaskSpec: pipelinev1.TaskSpec{
			Steps: []pipelinev1.Step{{
				Name:   "echo",
				Image:  identityStepImage,
				Script: "#!/bin/sh\nset -eu\necho " + name + "-ok\n",
			}},
		}},
	}
}

func waitPipelineRunOnOneSpoke(prName, namespace string) spokeTarget {
	GinkgoHelper()
	diag := func() string { return identityDiagnostics(namespace, prName) }
	Eventually(func(g Gomega) {
		got := &pipelinev1.PipelineRun{}
		g.Expect(hubClient.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: prName}, got)).To(Succeed())
		g.Expect(got.Spec.ManagedBy).NotTo(BeNil())
		g.Expect(*got.Spec.ManagedBy).To(Equal(multiKueueManagedBy))
	}).WithTimeout(2*time.Minute).WithPolling(2*time.Second).Should(Succeed(), diag)

	var winner spokeTarget
	Eventually(func(g Gomega) {
		winners := spokesWithTaskPods(g, namespace, prName)
		g.Expect(winners).To(HaveLen(1), "expected TaskRun pods on exactly one spoke")
		winner = winners[0]
		g.Expect(taskPods(g, hubClient, namespace, prName)).To(BeEmpty())
	}).WithTimeout(7*time.Minute+30*time.Second).WithPolling(5*time.Second).Should(Succeed(), diag)

	Eventually(func(g Gomega) {
		got := &pipelinev1.PipelineRun{}
		g.Expect(hubClient.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: prName}, got)).To(Succeed())
		g.Expect(pipelineRunFailed(got)).NotTo(BeTrue(), "PipelineRun %s failed", prName)
		g.Expect(pipelineRunSucceeded(got)).To(BeTrue(), "PipelineRun %s not Succeeded yet", prName)
	}).WithTimeout(10*time.Minute).WithPolling(5*time.Second).Should(Succeed(), diag)
	return winner
}

func spokesWithTaskPods(g Gomega, namespace, prName string) []spokeTarget {
	var winners []spokeTarget
	for _, s := range spokes {
		if len(taskPods(g, s.client, namespace, prName)) > 0 {
			winners = append(winners, s)
		}
	}
	return winners
}

func taskPods(g Gomega, c crclient.Client, namespace, prName string) []corev1.Pod {
	var list corev1.PodList
	g.Expect(c.List(context.Background(), &list,
		crclient.InNamespace(namespace),
		crclient.MatchingLabels{"tekton.dev/pipelineRun": prName},
	)).To(Succeed())
	var pods []corev1.Pod
	for i := range list.Items {
		if list.Items[i].Labels["tekton.dev/pipelineTask"] != "" {
			pods = append(pods, list.Items[i])
		}
	}
	return pods
}

func assertTaskPodServiceAccounts(winner spokeTarget, namespace, prName string, want map[string]string) {
	GinkgoHelper()
	pods := taskPods(Default, winner.client, namespace, prName)
	seen := map[string]struct{}{}
	for i := range pods {
		task := pods[i].Labels["tekton.dev/pipelineTask"]
		sa, ok := want[task]
		Expect(ok).To(BeTrue(), "unexpected task pod %s", task)
		Expect(pods[i].Spec.ServiceAccountName).To(Equal(sa), "pod %s", pods[i].Name)
		seen[task] = struct{}{}
	}
	for task := range want {
		Expect(seen).To(HaveKey(task))
	}
}

func expectBuildRunnerAccess(s spokeTarget, namespace, sa string) {
	GinkgoHelper()
	for _, check := range []struct{ group, resource string }{
		{group: "", resource: "secrets"},
		{group: "tekton.dev", resource: "pipelineruns"},
		{group: "tekton.dev", resource: "taskruns"},
	} {
		sar := &authzv1.SubjectAccessReview{
			Spec: authzv1.SubjectAccessReviewSpec{
				User: "system:serviceaccount:" + namespace + ":" + sa,
				ResourceAttributes: &authzv1.ResourceAttributes{
					Namespace: namespace,
					Verb:      "list",
					Group:     check.group,
					Resource:  check.resource,
				},
			},
		}
		Expect(s.client.Create(context.Background(), sar)).To(Succeed())
		Expect(sar.Status.Allowed).To(BeTrue(),
			"%s list %s/%s: %s", sa, check.group, check.resource, sar.Status.Reason)
	}
}

func identityDiagnostics(namespace, prName string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "identity diagnostics PipelineRun %s/%s\n", namespace, prName)
	got := &pipelinev1.PipelineRun{}
	if err := hubClient.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: prName}, got); err != nil {
		fmt.Fprintf(&b, "  hub PipelineRun: %v\n", err)
	} else {
		fmt.Fprintf(&b, "  hub succeeded=%v failed=%v managedBy=%v\n",
			pipelineRunSucceeded(got), pipelineRunFailed(got), got.Spec.ManagedBy)
		if cond := got.Status.GetCondition(apis.ConditionSucceeded); cond != nil {
			fmt.Fprintf(&b, "  hub condition: %s\n", cond.Message)
		}
	}
	fmt.Fprintf(&b, "  hub task pods: %d\n", len(taskPods(Default, hubClient, namespace, prName)))
	for _, s := range spokes {
		pods := taskPods(Default, s.client, namespace, prName)
		fmt.Fprintf(&b, "  spoke %s task pods: %d\n", s.name, len(pods))
		for i := range pods {
			fmt.Fprintf(&b, "    %s task=%s sa=%s phase=%s\n",
				pods[i].Name, pods[i].Labels["tekton.dev/pipelineTask"], pods[i].Spec.ServiceAccountName, pods[i].Status.Phase)
		}
	}
	return b.String()
}
