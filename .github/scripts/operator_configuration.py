"""Select configuration evidence for unattended publication."""

import re

import yaml


RESOURCE_NAMES = {
    "cluster_policy.yaml": ("nvidia.com/v1", "ClusterPolicy"),
    "nodefeaturediscovery.yaml": ("nfd.openshift.io/v1", "NodeFeatureDiscovery"),
    "nic-cluster-policy.yaml": ("mellanox.com/v1alpha1", "NicClusterPolicy"),
}

GPU_FLAGS = {
    "ccManager": ("enabled",), "cdi": ("enabled", "default", "nriPluginEnabled"),
    "dcgm": ("enabled",), "dcgmExporter": ("enabled",), "devicePlugin": ("enabled",),
    "driver": ("enabled", "usePrecompiled", "useNvidiaDriverCRD"), "gdrcopy": ("enabled",),
    "gds": ("enabled",), "gfd": ("enabled",), "migManager": ("enabled",),
    "nodeStatusExporter": ("enabled",), "operator": ("use_ocp_driver_toolkit",),
    "sandboxWorkloads": ("enabled",), "toolkit": ("enabled",),
    "vgpuManager": ("enabled",), "vgpuDeviceManager": ("enabled",),
}
REGISTRIES = {"nvcr.io", "registry.redhat.io", "registry.access.redhat.com", "registry.stage.redhat.io", "quay.io", "docker.io"}
IMAGE_FIELDS = {
    "repository": r"[a-z0-9.-]+(?:/[a-z0-9][a-z0-9._-]*)*",
    "image": r"[a-z0-9][a-z0-9._-]*(?:/[a-z0-9][a-z0-9._-]*)*(?:@sha256:[a-f0-9]{64})?",
    "version": r"(?:v?\d[\w.-]*|doca[0-9][\w.-]*|latest|master|sha256:[a-f0-9]{64})",
}


def mapping(value):
    return value if isinstance(value, dict) else {}


def flags(spec, names):
    return {key: spec[key] for key in names if type(spec.get(key)) is bool}


def image_fields(spec):
    selected = {}
    for key, pattern in IMAGE_FIELDS.items():
        value = spec.get(key)
        if isinstance(value, str) and len(value) <= 200 and re.fullmatch(pattern, value, re.ASCII):
            selected[key] = value
    if selected.get("repository", "").split("/", 1)[0] not in REGISTRIES:
        selected.pop("repository", None)
    image_host, slash, _ = selected.get("image", "").partition("/")
    if slash and "." in image_host and image_host not in REGISTRIES:
        selected.pop("image", None)
    return selected


def gpu_spec(spec):
    result = {}
    for section, keys in GPU_FLAGS.items():
        if kept := flags(mapping(spec.get(section)), keys):
            result[section] = kept
    driver = mapping(spec.get("driver"))
    if image := image_fields(driver):
        result.setdefault("driver", {}).update(image)
    mig = mapping(spec.get("mig")).get("strategy")
    if mig in ("none", "single", "mixed"):
        result["mig"] = {"strategy": mig}
    return result


def nfd_spec(spec):
    selected = flags(spec, ("enableTaints", "prunerOnDelete", "topologyUpdater"))
    operand = mapping(spec.get("operand"))
    kept = image_fields(operand)
    if operand.get("imagePullPolicy") in ("Always", "IfNotPresent", "Never"):
        kept["imagePullPolicy"] = operand["imagePullPolicy"]
    port = operand.get("servicePort")
    if type(port) is int and 1 <= port <= 65535:
        kept["servicePort"] = port
    if kept:
        selected["operand"] = kept
    return selected


def nno_spec(spec):
    driver = mapping(spec.get("ofedDriver"))
    selected = {**image_fields(driver), **flags(driver, ("forcePrecompiled",))}
    return {"ofedDriver": selected} if selected else {}


SPEC_FIELDS = {"ClusterPolicy": gpu_spec, "NodeFeatureDiscovery": nfd_spec, "NicClusterPolicy": nno_spec}


def configuration_yaml(filename, content):
    """Keep typed settings and public image references from the expected resource."""
    try:
        document = yaml.safe_load(content)
    except yaml.YAMLError:
        raise ValueError("invalid configuration YAML") from None
    api_version, kind = RESOURCE_NAMES[filename]
    is_list = mapping(document).get("kind") == "List"
    resources = document.get("items") if is_list else [document]
    if document is None or resources == []:
        return None
    if not isinstance(resources, list):
        raise ValueError("configuration resource list is malformed")

    selected = []
    for resource in resources:
        resource = mapping(resource)
        if resource.get("kind") != kind or resource.get("apiVersion") != api_version:
            raise ValueError("unexpected configuration resource")
        entry = {"apiVersion": api_version, "kind": kind}
        name = mapping(resource.get("metadata")).get("name")
        if isinstance(name, str) and re.fullmatch(r"[a-z][a-z0-9-]{0,62}", name):
            entry["metadata"] = {"name": name}
        entry["spec"] = SPEC_FIELDS[kind](mapping(resource.get("spec")))
        selected.append(entry)
    value = {"apiVersion": "v1", "kind": "List", "items": selected} if is_list else selected[0]
    return yaml.safe_dump(value, sort_keys=False)
