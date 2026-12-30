package olm

import (
	"context"
	"fmt"
	"strings"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ListClusterServiceVersion returns clusterserviceversion inventory in the given namespace.
func ListClusterServiceVersion(
	apiClient *clients.Settings,
	nsname string,
	options ...metav1.ListOptions) ([]*ClusterServiceVersionBuilder, error) {
	if nsname == "" {
		glog.V(100).Infof("clusterserviceversion 'nsname' parameter can not be empty")

		return nil, fmt.Errorf("failed to list clusterserviceversion, 'nsname' parameter is empty")
	}

	passedOptions := metav1.ListOptions{}
	logMessage := fmt.Sprintf("Listing clusterserviceversion in the namespace %s", nsname)

	if len(options) > 1 {
		glog.V(100).Infof("'options' parameter must be empty or single-valued")

		return nil, fmt.Errorf("error: more than one ListOptions was passed")
	}

	if len(options) == 1 {
		passedOptions = options[0]
		logMessage += fmt.Sprintf(" with the options %v", passedOptions)
	}

	glog.V(100).Infof(logMessage)

	csvList, err := apiClient.OperatorsV1alpha1Interface.ClusterServiceVersions(nsname).List(
		context.TODO(), passedOptions)

	if err != nil {
		glog.V(100).Infof("Failed to list clusterserviceversion in the nsname %s due to %s", nsname, err.Error())

		return nil, err
	}

	var csvObjects []*ClusterServiceVersionBuilder

	for _, runningCSV := range csvList.Items {
		copiedCSV := runningCSV
		csvBuilder := &ClusterServiceVersionBuilder{
			apiClient:  apiClient,
			Object:     &copiedCSV,
			Definition: &copiedCSV,
		}

		csvObjects = append(csvObjects, csvBuilder)
	}

	return csvObjects, nil
}

// ListClusterServiceVersionWithNamePattern returns a cluster-wide clusterserviceversion inventory
// filtered by the name pattern.
func ListClusterServiceVersionWithNamePattern(
	apiClient *clients.Settings,
	namePattern string,
	nsname string,
	options ...metav1.ListOptions) ([]*ClusterServiceVersionBuilder, error) {
	if namePattern == "" {
		glog.V(100).Info(
			"The namePattern field to filter out all relevant clusterserviceversion cannot be empty")

		return nil, fmt.Errorf(
			"the namePattern field to filter out all relevant clusterserviceversion cannot be empty")
	}

	glog.V(100).Infof("Listing clusterserviceversion filtered by the name pattern %s in %s namespace",
		namePattern, nsname)

	notFilteredCsvList, err := ListClusterServiceVersion(apiClient, nsname, options...)

	if err != nil {
		glog.V(100).Infof("Failed to list all clusterserviceversions in namespace %s due to %s",
			nsname, err.Error())

		return nil, err
	}

	var finalCsvList []*ClusterServiceVersionBuilder

	for _, foundCsv := range notFilteredCsvList {
		if strings.Contains(foundCsv.Definition.Name, namePattern) {
			finalCsvList = append(finalCsvList, foundCsv)
		}
	}

	return finalCsvList, nil
}

// PackageCSVsExist reports whether at least one CSV whose name contains packageName exists in
// namespace.
func PackageCSVsExist(apiClient *clients.Settings, packageName, namespace string) (bool, error) {
	csvs, err := ListClusterServiceVersionWithNamePattern(apiClient, packageName, namespace)
	if err != nil {
		return false, fmt.Errorf("failed to list %q CSVs in namespace %q: %w",
			packageName, namespace, err)
	}

	return len(csvs) > 0, nil
}

// PackageCSVsExistInAllNamespaces reports whether at least one CSV whose name contains
// packageName exists anywhere in the cluster.
func PackageCSVsExistInAllNamespaces(apiClient *clients.Settings, packageName string) (bool, error) {
	csvs, err := listClusterServiceVersionWithNamePatternInAllNamespaces(apiClient, packageName)
	if err != nil {
		return false, fmt.Errorf("failed to list %q CSVs in all namespaces: %w", packageName, err)
	}

	return len(csvs) > 0, nil
}

// listClusterServiceVersionWithNamePatternInAllNamespaces returns a cluster-wide
// clusterserviceversion inventory filtered by the name pattern.
func listClusterServiceVersionWithNamePatternInAllNamespaces(
	apiClient *clients.Settings,
	namePattern string,
	options ...metav1.ListOptions) ([]*ClusterServiceVersionBuilder, error) {
	if namePattern == "" {
		glog.V(100).Info(
			"The namePattern field to filter out all relevant clusterserviceversion cannot be empty")

		return nil, fmt.Errorf(
			"the namePattern field to filter out all relevant clusterserviceversion cannot be empty")
	}

	notFilteredCsvList, err := ListClusterServiceVersionInAllNamespaces(apiClient, options...)
	if err != nil {
		glog.V(100).Infof("Failed to list all clusterserviceversions due to %s", err.Error())

		return nil, err
	}

	var finalCsvList []*ClusterServiceVersionBuilder

	for _, foundCsv := range notFilteredCsvList {
		if strings.Contains(foundCsv.Definition.Name, namePattern) {
			finalCsvList = append(finalCsvList, foundCsv)
		}
	}

	return finalCsvList, nil
}

// UniquePackageCSV returns the only CSV whose name contains packageName in namespace. Multiple
// matches make the installed state ambiguous and are reported as an error.
func UniquePackageCSV(
	apiClient *clients.Settings, packageName, namespace string) (*ClusterServiceVersionBuilder, error) {
	csvs, err := ListClusterServiceVersionWithNamePattern(apiClient, packageName, namespace)
	if err != nil {
		return nil, fmt.Errorf("failed to list %q CSVs in namespace %q: %w",
			packageName, namespace, err)
	}
	if len(csvs) != 1 {
		names := make([]string, 0, len(csvs))
		for _, csv := range csvs {
			names = append(names, csv.Definition.Name)
		}

		return nil, fmt.Errorf("expected exactly one %q CSV in namespace %q, found %d (%v)",
			packageName, namespace, len(csvs), names)
	}

	return csvs[0], nil
}

// ListClusterServiceVersionInAllNamespaces returns cluster-wide clusterserviceversion inventory.
func ListClusterServiceVersionInAllNamespaces(
	apiClient *clients.Settings,
	options ...metav1.ListOptions) ([]*ClusterServiceVersionBuilder, error) {
	passedOptions := metav1.ListOptions{}
	logMessage := "Listing CSVs in all namespaces"

	if len(options) > 1 {
		glog.V(100).Infof("'options' parameter must be empty or single-valued")

		return nil, fmt.Errorf("error: more than one ListOptions was passed")
	}

	if len(options) == 1 {
		passedOptions = options[0]
		logMessage += fmt.Sprintf(" with the options %v", passedOptions)
	}

	glog.V(100).Infof(logMessage)

	csvList, err := apiClient.ClusterServiceVersions("").List(context.TODO(), passedOptions)

	if err != nil {
		glog.V(100).Infof("Failed to list CSVs in all namespaces due to %s", err.Error())

		return nil, err
	}

	var csvObjects []*ClusterServiceVersionBuilder

	for _, csvs := range csvList.Items {
		copiedCSV := csvs
		csvBuilder := &ClusterServiceVersionBuilder{
			apiClient:  apiClient,
			Object:     &copiedCSV,
			Definition: &copiedCSV,
		}

		csvObjects = append(csvObjects, csvBuilder)
	}

	return csvObjects, nil
}
