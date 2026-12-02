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

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
)

// ContainerSpec defines customizations for a specific container.
// This type is reused across all deployment specs.
type ContainerSpec struct {
	// Resources specifies the resource requirements for the container.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// Env specifies environment variables for the container.
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`
}

// LogLevel sets the minimum severity for log output.
// +kubebuilder:validation:Enum=debug;info;warn;error
type LogLevel string

const (
	LogLevelDebug LogLevel = "debug"
	LogLevelInfo  LogLevel = "info"
	LogLevelWarn  LogLevel = "warn"
	LogLevelError LogLevel = "error"
)

// LogEncoder sets the log encoding format for controller-runtime based services.
// "json" produces structured JSON logs (upstream default), "console" produces
// human-readable output useful for development and debugging.
// +kubebuilder:validation:Enum=json;console
type LogEncoder string

const (
	LogEncoderJSON    LogEncoder = "json"
	LogEncoderConsole LogEncoder = "console"

	// ZapEncoderArg is the CLI flag that sets the log encoding format on
	// controller-runtime based services.
	ZapEncoderArg = "--zap-encoder"
)

// TrustedCAConfigMap references a ConfigMap that contains a PEM CA bundle.
// The ConfigMap must exist in the component's namespace.
//
// This type is intentionally defined in common_types.go for reuse across
// component specs (e.g. image-controller, integration-service) that have
// similar CA mount patterns. When adding trustedCA support to another
// component, embed a *TrustedCAConfigMap field in its config spec and apply
// the mount in that component's deployment overlay. Name and Key are
// validated by the CRD schema (OpenAPI pattern plus CEL rejecting "." and "..").
type TrustedCAConfigMap struct {
	// Name is the name of the ConfigMap containing the CA bundle.
	// Must be a valid Kubernetes DNS-1123 subdomain (same rules as ConfigMap names).
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`
	// Key is the key within the ConfigMap that contains the CA bundle in PEM format.
	// Must be a valid ConfigMap key: alphanumeric characters, '-', '_' or '.', max 253 chars.
	// "." and ".." are rejected (they match the ConfigMap key pattern but are not safe filenames).
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[-._a-zA-Z0-9]+$`
	// +kubebuilder:validation:XValidation:rule="self != '.' && self != '..'",message="key must not be '.' or '..'"
	Key string `json:"key"`
}

// ControllerManagerDeploymentSpec defines customizations for the controller-manager deployment.
type ControllerManagerDeploymentSpec struct {
	// Replicas is the number of replicas for the controller-manager deployment.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	Replicas int32 `json:"replicas,omitempty"`
	// Manager defines customizations for the manager container.
	// +optional
	Manager *ContainerSpec `json:"manager,omitempty"`
}

// OperandNamespaceSpec contains namespace configuration forwarded from the
// top-level Konflux CR to an operand CR.
type OperandNamespaceSpec struct {
	// NamespacePrefix is prepended to the namespaces managed by this operand,
	// except for shared namespaces that are part of the public cluster API.
	// It must include the trailing separator when one is required, for example
	// "team-a-". An empty value preserves the default namespace names.
	// The prefix is immutable after installation.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=48
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?-$`
	NamespacePrefix string `json:"namespacePrefix,omitempty"`
}
