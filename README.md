# RiverGate ANUBIS CSI provider

This repository contains the standalone rivergate-anubis-csi-provider service for the Kubernetes Secrets Store CSI Driver. It implements the driver's gRPC provider API and returns authorized RiverGate secret values as mounted files.

The provider is separate from the Kubernetes operators and has its own Go module, container image, CI workflow, release tags, and Helm chart.

## Install

Install the Kubernetes Secrets Store CSI Driver separately. Configure its CSIDriver resource to request the rivergate audience and set requiresRepublish: true; enable the driver's rotation reconciler if mounted files should refresh.

Install RiverGate's provider chart from the sibling rivergate-helm repository:

~~~sh
helm repo add rivergate https://charts.rivergate.dev
helm repo update
helm upgrade --install rivergate-anubis-csi-provider rivergate/rivergate-anubis-csi-provider \
  --namespace kube-system --create-namespace \
  --set rivergate.serverURL=https://rivergate.example.com
~~~

The provider chart installs a DaemonSet that exposes its Unix socket through the host path expected by the CSI Driver. The provider does not need Kubernetes API RBAC.

## SecretProviderClass

Supply the per-Pod ServiceAccount token through the CSI Driver token request. Map the workload's ServiceAccount identity to a RiverGate machine principal and grant it only the needed secret_reader policy.

~~~yaml
apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata:
  name: rivergate-app
  namespace: default
spec:
  provider: rivergate-anubis
  parameters:
    clusterID: prod-cluster
    organization: example
    project: payments
    environment: prod
    objects: |
      - secret: database-password
        fileName: password
---
apiVersion: v1
kind: Pod
metadata:
  name: rivergate-app
  namespace: default
spec:
  serviceAccountName: payments-api
  containers:
    - name: app
      image: example.invalid/payments-api:latest
      volumeMounts:
        - name: secrets
          mountPath: /var/run/secrets/rivergate
          readOnly: true
  volumes:
    - name: secrets
      csi:
        driver: secrets-store.csi.k8s.io
        readOnly: true
        volumeAttributes:
          secretProviderClass: rivergate-app
~~~

The objects list accepts up to 64 entries. Each entry's secret is a RiverGate secret ID and fileName must be a simple filename. Total mounted content is limited to 1 MiB per request. The CSI file permission is honored; when omitted files default to mode 0444.

## Build and validate

With the sibling rivergate-sdk-go checkout available:

~~~sh
make build
make test
make lint
make image
~~~

Push anubis-csi-provider-v<VERSION> to build and publish only this provider image to ghcr.io/rivergate-dev/rivergate-anubis-csi-provider. The Helm chart has its own independent version tag, documented in rivergate-helm.
