package clients

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	goclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// ResourceListResult describes the exact outcome of listing a resource.
type ResourceListResult int

const (
	// ResourceListMissing means the API resource or kind is not served.
	ResourceListMissing ResourceListResult = iota
	// ResourceListEmpty means the resource is served and contains no objects.
	ResourceListEmpty
	// ResourceListHasObjects means the resource is served and contains at least one object.
	ResourceListHasObjects
)

// IsObjectNotFound reports whether err means that the requested object is absent.
func IsObjectNotFound(err error) bool {
	return apierrors.IsNotFound(err)
}

// IsKindNotServed reports whether err means that the requested API kind is not served.
func IsKindNotServed(err error) bool {
	return meta.IsNoMatchError(err)
}

// ListResources lists objects and returns the exact outcome. It reports API and client errors
// separately from an absent API resource or kind.
func ListResources(
	apiClient *Settings, list goclient.ObjectList, resourceDescription string) (ResourceListResult, error) {
	if apiClient == nil {
		return ResourceListMissing, fmt.Errorf("API client cannot be nil when listing %s", resourceDescription)
	}
	if list == nil {
		return ResourceListMissing, fmt.Errorf("resource list cannot be nil when listing %s", resourceDescription)
	}

	if err := apiClient.List(context.TODO(), list); err != nil {
		if IsObjectNotFound(err) || IsKindNotServed(err) {
			return ResourceListMissing, nil
		}
		return ResourceListMissing, fmt.Errorf("failed to list %s: %w", resourceDescription, err)
	}

	if meta.LenList(list) == 0 {
		return ResourceListEmpty, nil
	}

	return ResourceListHasObjects, nil
}
