---
nav_order: 5
---

# 🏷️ Adding Tags to Created Volumes

Add tags to volumes for better tracking by specifying the `linodebs.csi.linode.com/volumeTags` parameter.

New volumes are also tagged with their Kubernetes workload identity: `ns-<namespace>` and `<namespace>-<pvc-name>`. The CSI provisioner is configured to pass PVC metadata to the driver, so these tags are added automatically.

## 🔑 Example StorageClass with Tags

```yaml
allowVolumeExpansion: true
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  annotations:
    storageclass.kubernetes.io/is-default-class: "true"
  name: linode-block-storage
  namespace: kube-system
provisioner: linodebs.csi.linode.com
parameters:
  linodebs.csi.linode.com/volumeTags: "foo, bar"
```
