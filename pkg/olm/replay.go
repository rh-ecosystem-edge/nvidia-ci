package olm

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/testconfig"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CatalogSnapshot returns an immutable reference when OLM or its running
// registry pod reports one.
func CatalogSnapshot(ctx context.Context, api *clients.Settings, name, namespace string) string {
	source, err := api.CatalogSources(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return ""
	}
	if testconfig.ImmutableRef(source.Spec.Image) {
		return source.Spec.Image
	}
	pods, err := api.Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "olm.catalogSource=" + name})
	if err != nil {
		return ""
	}
	var selected string
	for _, item := range pods.Items {
		for _, status := range item.Status.ContainerStatuses {
			if !status.Ready || status.Image != source.Spec.Image {
				continue
			}
			image := strings.TrimPrefix(status.ImageID, "docker-pullable://")
			if !testconfig.ImmutableRef(image) || (selected != "" && selected != image) {
				return ""
			}
			selected = image
		}
	}
	return selected
}

func CheckReplayCatalog(expectedImage, actualImage, expectedCSV, csv string) error {
	if expectedImage != "" && !testconfig.SameImage(expectedImage, actualImage) {
		return errors.New("prepared cluster does not have the catalog snapshot recorded in the replay file")
	}
	if expectedCSV != "" && expectedCSV != csv {
		return fmt.Errorf("catalog or installed operator does not match the recorded CSV %s", expectedCSV)
	}
	return nil
}
