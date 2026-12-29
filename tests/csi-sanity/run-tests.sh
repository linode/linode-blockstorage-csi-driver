#!/bin/bash
set -euf -o pipefail

# Define the CSI endpoint for the sanity tests
CSI_ENDPOINT="dns:///127.0.0.1:10000"

# Define the scripts for creating and deleting directories in the pod
CREATE_DIRECTORY="./tests/csi-sanity/mkdir_in_pod.sh"
DELETE_DIRECTORY="./tests/csi-sanity/rmdir_in_pod.sh"

# Define the list of tests to skip as an array
SKIP_TESTS=(
   # Historical skip; the reason for excluding this case is not documented.
   "WithCapacity"
   # Need to skip it because we do not support volume snapshots
   # The driver returns Internal instead of NotFound for an invalid or missing clone source.
   "should fail when the volume source volume is not found"
   # This case fails because we currently do not support read only volume creation on the linode side
   # but we are supporting it in the CSI driver by mounting the volume as read only
   "should fail when the volume is already published but is incompatible"
)

# Join the array into a single string with '|' as the separator
SKIP_TESTS_STRING=$(
                    IFS='|'
                             echo "${SKIP_TESTS[*]}"
)

# Scope ListVolumes to volumes created by this test run. Without this, ListVolumes
# returns every volume in the Linode account, so unrelated volumes created or deleted
# concurrently make the "check the presence of new volumes ..." sanity test flaky.
# The prefix is random per run so that sanity runs for different branches/PRs sharing
# the same Linode account do not see each other's volumes. It is exactly the 12 character
# maximum ("san-" + 8 hex chars) and may be overridden via CSI_SANITY_VOLUME_PREFIX.
VOLUME_PREFIX="${CSI_SANITY_VOLUME_PREFIX:-san-$(openssl rand -hex 4)}"
echo "Using volume label prefix: ${VOLUME_PREFIX}"
# Create socat statefulset
kubectl apply -f tests/csi-sanity/socat.yaml

# Wait for pod to be ready
kubectl wait --for=condition=ready --timeout=60s pods/csi-socat-0

# Patch the NodeServer daemonset with the sanity-test environment variables.
# The csi-sanity check require CrateVolume and ListVolume calls to be working.

# Warning: This patch expects the csi-linode-plugin container to be the 2nd container
# in the manifest
kubectl patch daemonset csi-linode-node \
   -n kube-system \
   --type='json' \
   -p='[
    {
      "op": "add",
      "path": "/spec/template/spec/containers/1/env/-",
      "value": {
        "name": "LINODE_VOLUME_LABEL_PREFIX",
        "value": "'"${VOLUME_PREFIX}"'"
      }
    },
    {
      "op": "add",
      "path": "/spec/template/spec/containers/1/env/-",
      "value": {
        "name": "LINODE_LIST_VOLUMES_FILTER_BY_PREFIX",
        "value": "true"
      }
    },
    {
      "op": "add",
      "path": "/spec/template/spec/containers/1/env/-",
      "value": {
        "name": "LINODE_URL",
        "value": "https://api.linode.com/v4"
      }
    },
    {
      "op": "add",
      "path": "/spec/template/spec/containers/1/env/-",
      "value": {
        "name": "LINODE_TOKEN",
        "valueFrom": {
          "secretKeyRef": {
            "name": "linode",
            "key": "token"
          }
        }
      }
    }
  ]'

echo "Waiting for daemonset csi-linode-node to be ready"
kubectl rollout status daemonset/csi-linode-node -n kube-system
kubectl wait --namespace kube-system --for=condition=Ready pods --selector=app=csi-linode-node --timeout=180s

# Start the port forwarding in the background and log output to a file
nohup kubectl port-forward pods/csi-socat-0 10000:10000 >port-forward.log  2>&1 &

# Run the csi-sanity tests with the specified parameters
csi-sanity --ginkgo.vv --ginkgo.trace --ginkgo.skip "$SKIP_TESTS_STRING" --csi.endpoint="$CSI_ENDPOINT" --csi.createstagingpathcmd="$CREATE_DIRECTORY" --csi.createmountpathcmd="$CREATE_DIRECTORY" --csi.removestagingpathcmd="$DELETE_DIRECTORY" --csi.removemountpathcmd="$DELETE_DIRECTORY"

# Find the process ID (PID) of the kubectl port-forward command using the specified port
PID=$(lsof -t -i :10000 -sTCP:LISTEN)

# Check if a PID was found and kill the process if it exists
if [ -z "$PID" ]; then
   echo "No process found on port 10000."
else
   kill -9 "$PID"
   echo "Process on port 10000 with PID $PID has been killed."
fi

# Remove the socat statefulset
kubectl delete -f tests/csi-sanity/socat.yaml
