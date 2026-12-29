// Package testenv adds runtime selections to the replay file opened by the runner.
package testenv

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/golang/glog"
)

const (
	artifactEnv = "TEST_ENV_ARTIFACT"
	replayEnv   = "TEST_ENV_REPLAY"
	enabled     = "true"

	OCPVersion         = "OBSERVED_OCP_VERSION"
	GPUVersion         = "OBSERVED_GPU_OPERATOR_VERSION"
	NNOVersion         = "OBSERVED_NNO_OPERATOR_VERSION"
	GPUKernel          = "OBSERVED_GPU_WORKER_KERNEL"
	NNOKernel          = "OBSERVED_NNO_WORKER_KERNEL"
	OFEDImage          = "OBSERVED_OFED_IMAGE"
	OFEDManifestDigest = "OBSERVED_OFED_MANIFEST_DIGEST"
	GPUChannel         = "NVIDIAGPU_SUBSCRIPTION_CHANNEL"
	NNOChannel         = "NVIDIANETWORK_SUBSCRIPTION_CHANNEL"
	GPUBranches        = "NVIDIAGPU_PRECOMPILED_DRIVER_BRANCH"
	DRAChartVersion    = "DRA_CHART_VERSION"
	OFEDPullSpec       = "NVIDIANETWORK_OFED_DRIVER_PULLSPEC"
	OFEDDigest         = "NNO_SIGNED_DRIVER_MANIFEST_DIGEST"
)

var (
	setting = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9,+._-]*$`)
	image   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]*:[a-zA-Z0-9._-]+$`)
	digest  = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	warned  sync.Map
)

type field struct {
	Name  string
	Value string
}

// Wanted is true when an optional cluster lookup would capture or compare a value.
func Wanted(name string) bool {
	return os.Getenv(artifactEnv) != "" || (IsReplay() && os.Getenv(name) != "")
}

// IsReplay reports whether the runner loaded settings from a file.
func IsReplay() bool {
	return os.Getenv(replayEnv) == enabled
}

// Record appends one selection or observation at the point it is learned.
func Record(name, value string) {
	record(field{Name: name, Value: value})
}

// RecordOFED saves the tagged request and its manifest digest together.
func RecordOFED(pullSpec, manifestDigest string) {
	record(field{Name: OFEDPullSpec, Value: pullSpec}, field{Name: OFEDDigest, Value: manifestDigest})
}

func record(fields ...field) {
	path := os.Getenv(artifactEnv)
	replaying := IsReplay()
	if path == "" && !replaying {
		return
	}

	var entries strings.Builder
	for _, field := range fields {
		if field.Value == "" {
			continue
		}
		if !valid(field) {
			if path != "" {
				captureError(path, "could not publish an invalid runtime test setting")
			}
			return
		}
		if replaying && strings.HasPrefix(field.Name, "OBSERVED_") {
			if expected := os.Getenv(field.Name); expected != "" && expected != field.Value {
				if _, seen := warned.LoadOrStore(field, struct{}{}); !seen {
					glog.Warningf("test env: %s differs from CI (recorded %s, current %s)", field.Name, expected, field.Value)
				}
			}
		}
		entries.WriteString(field.Name + "=" + field.Value + "\n")
	}
	if path != "" && entries.Len() > 0 {
		if err := appendFile(path, entries.String(), os.O_WRONLY|os.O_APPEND); err != nil {
			captureError(path, "could not append runtime test settings")
		}
	}
}

func valid(field field) bool {
	switch field.Name {
	case OFEDPullSpec, OFEDImage:
		return image.MatchString(field.Value)
	case OFEDDigest, OFEDManifestDigest:
		return digest.MatchString(field.Value)
	case OCPVersion, GPUVersion, NNOVersion, GPUKernel, NNOKernel, GPUChannel, NNOChannel, GPUBranches, DRAChartVersion:
		return setting.MatchString(field.Value)
	default:
		return false
	}
}

func appendFile(path, value string, flags int) error {
	file, err := os.OpenFile(path, flags, 0644)
	if err != nil {
		return err
	}
	_, err = file.WriteString(value)
	return errors.Join(err, file.Close())
}

func captureError(path, reason string) {
	glog.Warning("test env: ", reason)
	errorPath := strings.TrimSuffix(path, filepath.Ext(path)) + ".capture-error.txt"
	if err := appendFile(errorPath, reason+"\n", os.O_CREATE|os.O_WRONLY|os.O_APPEND); err != nil {
		glog.Warning("test env: could not write capture error artifact")
	}
}
