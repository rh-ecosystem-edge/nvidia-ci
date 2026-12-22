"""Validate the resource types in the public must-gather files."""

import yaml


RESOURCE_NAMES = {
    "cluster_policy.yaml": ("nvidia.com/v1", "ClusterPolicy"),
    "nodefeaturediscovery.yaml": ("nfd.openshift.io/v1", "NodeFeatureDiscovery"),
    "nic-cluster-policy.yaml": ("mellanox.com/v1alpha1", "NicClusterPolicy"),
}


def validate_configuration(filename, content):
    """Check file shape without rewriting the producer's YAML."""
    try:
        document = yaml.safe_load(content)
    except yaml.YAMLError:
        raise ValueError("invalid configuration YAML") from None
    if document is None:
        return False
    api_version, kind = RESOURCE_NAMES[filename]
    is_list = filename == "nodefeaturediscovery.yaml" and isinstance(document, dict) and document.get("kind") == "List"
    if is_list and (document.get("apiVersion") != "v1" or document.keys() - {"apiVersion", "kind", "items"}):
        raise ValueError("unexpected configuration resource list envelope")
    resources = document.get("items") if is_list else [document]
    if not isinstance(resources, list):
        raise ValueError("configuration resource list is malformed")
    for resource in resources:
        if (not isinstance(resource, dict) or resource.get("kind") != kind
                or resource.get("apiVersion") != api_version or not isinstance(resource.get("spec"), dict)
                or resource.keys() - {"apiVersion", "kind", "metadata", "spec"}):
            raise ValueError("unexpected configuration resource")
        metadata = resource.get("metadata", {})
        if not isinstance(metadata, dict) or metadata.keys() - {"name", "namespace"}:
            raise ValueError("unexpected configuration metadata")
    return bool(resources)
