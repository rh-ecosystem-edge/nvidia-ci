package testconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"

	"go.yaml.in/yaml/v3"
)

// yamlTypes prevents yaml.v3 from coercing a scalar into a string or
// interpreting YAML 1.1 spellings such as "yes" as booleans.
func yamlTypes(node *yaml.Node, target reflect.Type) error {
	if target == reflect.TypeFor[yaml.Node]() {
		return nil
	}
	if target.Kind() == reflect.Pointer {
		return yamlTypes(node, target.Elem())
	}
	if node.Kind == yaml.AliasNode || node.ShortTag() == "!!null" {
		return errors.New("aliases and null settings are unsupported")
	}
	switch target.Kind() { //nolint:exhaustive // Only the field types used in the config schema are supported.
	case reflect.Struct:
		if node.Kind != yaml.MappingNode {
			return errors.New("expected mapping")
		}
		fields := make(map[string]reflect.Type, target.NumField())
		for i := range target.NumField() {
			field := target.Field(i)
			fields[strings.Split(field.Tag.Get("yaml"), ",")[0]] = field.Type
		}
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.ShortTag() != "!!str" || fields[key.Value] == nil {
				return errors.New("unknown YAML field")
			}
			if err := yamlTypes(node.Content[i+1], fields[key.Value]); err != nil {
				return err
			}
		}
	case reflect.Slice:
		if node.Kind != yaml.SequenceNode {
			return errors.New("expected sequence")
		}
		for _, entry := range node.Content {
			if err := yamlTypes(entry, target.Elem()); err != nil {
				return err
			}
		}
	case reflect.Map:
		if node.Kind != yaml.MappingNode {
			return errors.New("expected mapping")
		}
	case reflect.String:
		if node.ShortTag() != "!!str" {
			return errors.New("expected string")
		}
	case reflect.Bool:
		if node.ShortTag() != "!!bool" {
			return errors.New("expected boolean")
		}
	case reflect.Int, reflect.Int64:
		if node.ShortTag() != "!!int" {
			return errors.New("expected integer")
		}
	default:
		return errors.New("unsupported YAML field type")
	}
	return nil
}

// RuntimeValue validates the literal text copied from a CI handoff.
func RuntimeValue(value string) bool {
	return safeReference.MatchString(value)
}

func (c Config) CheckStageInputs() error {
	if c.NNO == nil {
		return nil
	}
	n := c.NNO
	if n.CleanupDriversOnly {
		if n.RDMA.Namespace == "" {
			return errors.New("NNO driver cleanup requires nno.rdma.namespace")
		}
		return nil
	}
	if n.RDMA.LinkType != "" && n.RDMA.LinkType != "ethernet" && n.RDMA.LinkType != "infiniband" {
		return errors.New("nno.rdma.linkType must be ethernet or infiniband")
	}
	if n.RDMA.NetworkType != "" && n.RDMA.NetworkType != "shared-device" && n.RDMA.NetworkType != "sriov" {
		return errors.New("nno.rdma.networkType must be shared-device or sriov")
	}
	if c.Replay != nil && c.Replay.RequireSecureBoot && n.OFED.UsePrecompiled &&
		!n.PreparePrecompiledOnly && n.OFED.PullSpec == "" {
		return errors.New("signed NNO stage requires the selected nno.ofed.pullSpec")
	}
	if n.PreparePrecompiledOnly || n.OFED.UsePrecompiled || n.RDMA.GPUDirect ||
		strings.Contains(c.Run.LabelFilter, "rdma-") {
		if n.RDMA.Client == "" || n.RDMA.Server == "" || n.RDMA.Client == n.RDMA.Server {
			return errors.New("this NNO stage requires two distinct RDMA workers or a profile that supplies them")
		}
	}
	return nil
}

func (c *Config) CheckPublication(public bool) error {
	if !public {
		return nil
	}
	for _, entry := range bindings(c) {
		value, ok := entry.value.(*string)
		if !ok || !strings.Contains(*value, "://") {
			continue
		}
		ref, err := url.Parse(*value)
		if err != nil || ref.User != nil || ref.RawQuery != "" || ref.Fragment != "" {
			return fmt.Errorf("cannot publish credential-bearing reference in %s", entry.name)
		}
	}
	if c.GPU != nil {
		for _, op := range c.GPU.ClusterPolicyPatch {
			if !publicPatch(op) {
				return errors.New("cannot publish an unrecognized ClusterPolicy patch value")
			}
		}
	}
	return nil
}

func publicPatch(op PatchOperation) bool {
	value, err := op.MarshalJSON()
	if err != nil {
		return false
	}
	var decoded struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(value, &decoded); err != nil {
		return false
	}
	switch op.Path {
	case "/spec/driver/version", "/spec/driver/image", "/spec/driver/repository", "/spec/driver/kernelModuleType":
		var text string
		return json.Unmarshal(decoded.Value, &text) == nil && safeReference.MatchString(text)
	case "/spec/driver/enabled":
		var enabled *bool
		return json.Unmarshal(decoded.Value, &enabled) == nil && enabled != nil
	case "/spec/driver/rdma":
		return string(decoded.Value) == `{"enabled":true}` || string(decoded.Value) == `{"enabled":false}`
	case "/spec/driver/env":
		return string(decoded.Value) == `[{"name":"IGNORE_PREEMPT_RT_PRESENCE","value":"1"}]`
	case "/spec/validator/cuda":
		return string(decoded.Value) == `{"env":[{"name":"WITH_WORKLOAD","value":"false"}]}`
	}
	return false
}
