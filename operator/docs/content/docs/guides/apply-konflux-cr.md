---
title: "Applying the Konflux Custom Resource"
linkTitle: "Applying the Konflux Custom Resource"
weight: 1
description: "How to create a Konflux Custom Resource and verify the installation is ready."
---

The Konflux Operator deploys all Konflux components from a single `Konflux` Custom Resource (CR).
This page covers how to apply a CR and verify that all components are ready.

## Create the Konflux Custom Resource

Apply one of the samples from `operator/config/samples/` (or create your own) and wait for
Konflux to be ready. See the [Examples]({{< relref "../examples" >}}) page for all example
configurations.

{{< alert color="warning" >}}
Do <strong>not</strong> use <code>konflux_v1alpha1_konflux.yaml</code> or
<code>konflux-e2e.yaml</code> on OpenShift or other internet-reachable clusters —
they contain demo users with static passwords intended for local Kind testing
only. Use <code>konflux-openshift.yaml</code> (OpenShift login) or configure OIDC
authentication instead.
{{< /alert >}}

```bash
kubectl apply -f operator/config/samples/<one of the sample files>
```

## Verify the Konflux CR is ready

Wait for the `Ready` condition if the deployment is still in progress:

```bash
kubectl wait --for=condition=Ready=True konflux konflux --timeout=15m
```

Check the Konflux CR status. When Konflux CR is ready, the output includes the UI URL:

```bash
kubectl get konflux konflux
NAME      READY   UI-URL                                                    AGE
konflux   True    https://konflux-ui-konflux-ui.apps.<cluster-domain>       10m
```

## Set a temporary UI banner

On Kind or OpenShift, administrators can patch `spec.info.spec.bannerOverride` on
`Konflux/konflux` to publish a temporary banner. The operator places it before
`spec.info.spec.banner.items` in the `banner-content.yaml` entry of
`konflux-info/konflux-banner-configmap`.

Set the override at runtime and omit it from GitOps manifests. When Argo CD
manages `Konflux/konflux`, add an `ignoreDifferences` rule for group
`konflux.konflux-ci.dev`, kind `Konflux`, and name `konflux` with the JSON pointer
`/spec/info/spec/bannerOverride`. Enable the `RespectIgnoreDifferences=true`
sync option to preserve the live override during sync.

```bash
kubectl patch konfluxes.konflux.konflux-ci.dev konflux --type=merge \
  -p '{"spec":{"info":{"spec":{"bannerOverride":{"type":"warning","summary":"Konflux is experiencing degraded performance."}}}}}'
```

Set the override to `null` to restore the configured list.

```bash
kubectl patch konfluxes.konflux.konflux-ci.dev konflux --type=merge \
  -p '{"spec":{"info":{"spec":{"bannerOverride":null}}}}'
```
