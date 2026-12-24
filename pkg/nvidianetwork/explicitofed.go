package nvidianetwork

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// ParseExplicitPrecompiledOFEDPullSpec identifies a staging image and confirms
// its tag matches the worker kernel, NFD OS tag, and architecture.
func ParseExplicitPrecompiledOFEDPullSpec(
	pullSpec, kernelVersion, osTag, architecture string,
) (*OFEDImage, error) {
	pullSpec = strings.TrimSpace(pullSpec)
	osTag = strings.TrimSpace(osTag)
	if kernelVersion == "" || osTag == "" || architecture == "" {
		return nil, fmt.Errorf("worker kernel, OS tag, and architecture are required")
	}
	path, tag, found := strings.Cut(pullSpec, ":")
	repository := strings.TrimPrefix(path, precompiledOFEDRegistry+"/")
	if !strings.HasPrefix(path, precompiledOFEDRegistry+"/") || !found || tag == "" || strings.ContainsAny(tag, ":@/") ||
		(repository != precompiledOFEDRHEL9Repo && repository != precompiledOFEDRHEL10Repo) {
		return nil, fmt.Errorf("unsupported tagged staging pull specification %q", pullSpec)
	}
	suffix := (OFEDWorker{KernelVersion: kernelVersion, OSTag: osTag, Architecture: architecture}).tag("")
	if !strings.HasSuffix(tag, suffix) {
		return nil, fmt.Errorf("requested image tag %q must end with worker kernel/OS/architecture suffix %q", tag, suffix)
	}
	// Reuse the catalog path's repository/image/base-version mapping.
	selected := mapCatalogImage(CatalogImage{Repository: repository}, tag, kernelVersion)
	if selected != nil {
		selected.Version = strings.TrimSuffix(tag, suffix)
	}
	if selected == nil || !driverVersionRegexp.MatchString(dottedOFEDVersion(selected.Version)) {
		return nil, fmt.Errorf("requested image tag %q has no valid OFED base version", tag)
	}
	return selected, nil
}

// RequiresManifestDigest reports whether the compact tag needs digest-based deployment.
func (o *OFEDImage) RequiresManifestDigest() bool {
	return compactOFEDRegexp.MatchString(o.Version)
}

// ExplicitPolicyTarget returns the policy version and expected driver pod image.
func (o *OFEDImage) ExplicitPolicyTarget(manifestDigest string) (version, pullSpec string, err error) {
	if manifestDigest != "" {
		return manifestDigest, o.Repository + "/" + o.Image + "@" + manifestDigest, nil
	}
	if o.RequiresManifestDigest() {
		return "", "", fmt.Errorf("compact OFED version %q requires a resolved manifest digest", o.Version)
	}
	return o.Version, o.PullSpec(), nil
}

// CheckPrecompiledOFEDTag confirms the requested tag with the existing registry
// client. It never selects a replacement image or compares manifest digests.
func CheckPrecompiledOFEDTag(ctx context.Context, client CatalogClient, selected *OFEDImage) error {
	if selected == nil {
		return fmt.Errorf("explicit precompiled OFED image is required")
	}
	images, err := client.ListImages(ctx, "nvidia/"+selected.Image)
	if err != nil {
		return err
	}
	for _, image := range images {
		for _, tag := range image.Tags {
			if tag == selected.Tag {
				return nil
			}
		}
	}
	return fmt.Errorf("requested staging image %q is unavailable", selected.PullSpec())
}

// VerifyOFEDDriverPods requires a ready container using the exact requested image
// on each RDMA worker, and returns their runtime image IDs for evidence.
func VerifyOFEDDriverPods(pods []corev1.Pod, requestedImage string, workers []string) (map[string]string, error) {
	if len(workers) != 2 || workers[0] == "" || workers[1] == "" || workers[0] == workers[1] {
		return nil, fmt.Errorf("two distinct RDMA worker names are required")
	}
	imageIDs := make(map[string]string, len(workers))
	for _, worker := range workers {
		for _, pod := range pods {
			if pod.Spec.NodeName != worker || pod.Status.Phase != corev1.PodRunning || pod.DeletionTimestamp != nil {
				continue
			}
			for _, container := range pod.Status.ContainerStatuses {
				if container.Image == requestedImage && container.Ready && container.State.Running != nil &&
					strings.TrimSpace(container.ImageID) != "" {
					imageIDs[worker] = container.ImageID
				}
			}
		}
		if imageIDs[worker] == "" {
			return nil, fmt.Errorf("no ready, running OFED driver uses %q on RDMA worker %s", requestedImage, worker)
		}
	}
	return imageIDs, nil
}
