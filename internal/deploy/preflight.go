package deploy

import (
	"fmt"

	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	goclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// CustomResourceCheck describes a custom resource kind that must contain no objects before setup.
type CustomResourceCheck struct {
	List goclient.ObjectList
	Name string
	// RequireKindOnReuse rejects reuse when the API does not serve this custom resource kind.
	RequireKindOnReuse bool
}

// OperatorPreflightConfig selects the CSV and custom resources to check before setup.
type OperatorPreflightConfig struct {
	PackageName     string
	CSVNamespace    string // Empty searches all namespaces.
	InstallOperator bool
	CustomResources []CustomResourceCheck
}

// CheckOperatorPreflight rejects existing custom resources and checks CSV presence for the selected setup mode.
func CheckOperatorPreflight(apiClient *clients.Settings, cfg OperatorPreflightConfig) error {
	for _, resource := range cfg.CustomResources {
		result, err := clients.ListResources(apiClient, resource.List, resource.Name+" objects")
		if err != nil {
			return err
		}
		if result == clients.ResourceListHasObjects {
			return fmt.Errorf("%s objects already exist", resource.Name)
		}
		if result == clients.ResourceListMissing && !cfg.InstallOperator && resource.RequireKindOnReuse {
			return fmt.Errorf("%s API is not served", resource.Name)
		}
	}

	var (
		csvExists bool
		err       error
	)
	if cfg.CSVNamespace == "" {
		csvExists, err = olm.PackageCSVsExistInAllNamespaces(apiClient, cfg.PackageName)
	} else {
		csvExists, err = olm.PackageCSVsExist(apiClient, cfg.PackageName, cfg.CSVNamespace)
	}
	if err != nil {
		return err
	}

	if cfg.InstallOperator && csvExists {
		return fmt.Errorf("a %q CSV already exists", cfg.PackageName)
	}
	if !cfg.InstallOperator && !csvExists {
		return fmt.Errorf("no %q CSV exists for the pre-installed operator", cfg.PackageName)
	}

	return nil
}
