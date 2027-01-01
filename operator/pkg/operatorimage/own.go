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

// Package operatorimage resolves the container image this operator process is
// running from, so co-located workloads (e.g. the MultiKueue tenant-sync CronJob)
// can reuse the same install-time image without a CR-level image override.
package operatorimage

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// ManagerContainerName is the container name in the operator Deployment.
	ManagerContainerName = "manager"

	// PodNameEnv is set via the Downward API (metadata.name).
	PodNameEnv = "POD_NAME"
	// PodNamespaceEnv is set via the Downward API (metadata.namespace).
	PodNamespaceEnv = "POD_NAMESPACE"

	defaultServiceAccountNamespacePath = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
)

// serviceAccountNamespacePath is the in-cluster SA namespace file. Tests override
// it so hermetic runs do not depend on whether that path exists on the host.
var serviceAccountNamespacePath = defaultServiceAccountNamespacePath

// DefaultRetry is used at operator startup when the kubelet/API may still be settling.
var DefaultRetry = wait.Backoff{
	Duration: 200 * time.Millisecond,
	Factor:   1.5,
	Jitter:   0.1,
	Steps:    12, // caps total wait under 1m
}

// ResolveOwn returns the image of the manager container on this process's Pod.
// Identity comes from POD_NAME / POD_NAMESPACE (Downward API), with hostname and
// the serviceaccount namespace file as fallbacks.
//
// Prefer an uncached Reader (mgr.GetAPIReader()) so resolution does not require
// watching Pods in the operator namespace.
func ResolveOwn(ctx context.Context, c client.Reader) (string, error) {
	return ResolveOwnContainer(ctx, c, ManagerContainerName)
}

// ResolveOwnContainer is like ResolveOwn but selects a named container.
func ResolveOwnContainer(ctx context.Context, c client.Reader, containerName string) (string, error) {
	name, err := podName()
	if err != nil {
		return "", err
	}
	ns, err := podNamespace()
	if err != nil {
		return "", err
	}

	pod := &corev1.Pod{}
	if err := c.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, pod); err != nil {
		return "", fmt.Errorf("get operator pod %s/%s: %w", ns, name, err)
	}

	for i := range pod.Spec.Containers {
		ct := &pod.Spec.Containers[i]
		if ct.Name == containerName && ct.Image != "" {
			return ct.Image, nil
		}
	}
	return "", fmt.Errorf("operator pod %s/%s has no container %q with an image", ns, name, containerName)
}

// ResolveOwnWithRetry calls ResolveOwn until it succeeds or the backoff is exhausted.
func ResolveOwnWithRetry(ctx context.Context, c client.Reader, backoff wait.Backoff) (string, error) {
	var image string
	var lastErr error
	err := wait.ExponentialBackoffWithContext(ctx, backoff, func(ctx context.Context) (bool, error) {
		img, err := ResolveOwn(ctx, c)
		if err != nil {
			lastErr = err
			return false, nil // retry
		}
		image = img
		return true, nil
	})
	if err != nil {
		if ctx.Err() == nil && lastErr != nil {
			return "", fmt.Errorf("resolve operator image after retries: %w", lastErr)
		}
		return "", fmt.Errorf("resolve operator image after retries: %w", err)
	}
	return image, nil
}

func podName() (string, error) {
	if v := os.Getenv(PodNameEnv); v != "" {
		return v, nil
	}
	h, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("POD_NAME unset and hostname failed: %w", err)
	}
	if h == "" {
		return "", fmt.Errorf("POD_NAME unset and hostname empty")
	}
	return h, nil
}

func podNamespace() (string, error) {
	if v := os.Getenv(PodNamespaceEnv); v != "" {
		return v, nil
	}
	b, err := os.ReadFile(serviceAccountNamespacePath)
	if err != nil {
		return "", fmt.Errorf("%s unset and cannot read serviceaccount namespace: %w", PodNamespaceEnv, err)
	}
	ns := strings.TrimSpace(string(b))
	if ns == "" {
		return "", fmt.Errorf("%s unset and serviceaccount namespace empty", PodNamespaceEnv)
	}
	return ns, nil
}
