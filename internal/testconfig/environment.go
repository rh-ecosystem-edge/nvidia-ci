package testconfig

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
)

type binding struct {
	name      string
	value     any
	protected bool
}

func bindings(cfg *Config) []binding {
	var entries []binding
	var visit func(reflect.Value)
	visit = func(value reflect.Value) {
		for i := range value.NumField() {
			field := value.Field(i)
			tags := value.Type().Field(i).Tag
			if name := tags.Get("env"); name != "" {
				entries = append(entries, binding{name, field.Addr().Interface(), tags.Get("profile") == "true"})
				continue
			}
			if field.Kind() == reflect.Pointer && !field.IsNil() {
				field = field.Elem()
			}
			if field.Kind() == reflect.Struct {
				visit(field)
			}
		}
	}
	visit(reflect.ValueOf(cfg).Elem())
	return entries
}

func (b binding) set(raw string) error {
	switch value := b.value.(type) {
	case *string:
		*value = raw
	case *bool:
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			return err
		}
		*value = parsed
	case **bool:
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			return err
		}
		*value = &parsed
	case *int:
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			return err
		}
		*value = parsed
	case *InstallSource:
		bundle, err := strconv.ParseBool(raw)
		if err != nil {
			return err
		}
		*value = catalogInstall
		if bundle {
			*value = bundleInstall
		}
	case *Patch:
		if strings.TrimSpace(raw) == "" {
			return nil
		}
		patch, err := ParseClusterPolicyPatch(raw)
		if err != nil {
			return err
		}
		*value = patch
	default:
		return errors.New("unsupported environment binding")
	}
	return nil
}

func (b binding) get() (string, error) {
	switch value := b.value.(type) {
	case *string:
		return *value, nil
	case *bool:
		return strconv.FormatBool(*value), nil
	case **bool:
		return strconv.FormatBool(*value != nil && **value), nil
	case *int:
		return strconv.Itoa(*value), nil
	case *InstallSource:
		return strconv.FormatBool(*value == bundleInstall), nil
	case *Patch:
		if len(*value) == 0 {
			return "", nil
		}
		data, err := json.Marshal(value)
		return string(data), err
	}
	return "", errors.New("unsupported environment binding")
}

// FromLegacy captures the supported inputs after the legacy shell has applied its overrides.
func FromLegacy(lookup func(string) (string, bool), args []string) (Config, error) {
	cfg := defaults()
	cfg.Version = Version
	features, _ := lookup("TEST_FEATURES")
	cfg.Run.Suites = strings.Fields(features)
	cfg.defaultsForSuites()
	// NFD is shared by the GPU and NNO setup paths.
	if cfg.hasSuite("nvidiagpu") || cfg.hasSuite("nvidianetwork") {
		cfg.NFD = &NFD{}
	}
	for _, entry := range bindings(&cfg) {
		raw, present := legacyValue(lookup, entry.name)
		if !present {
			continue
		}
		switch entry.name {
		case "TEST_TRACE", "TEST_VERBOSE", "NO_COLOR":
			raw = strconv.FormatBool(raw == "true")
		}
		if err := entry.set(raw); err != nil {
			return Config{}, fmt.Errorf("cannot capture %s", entry.name)
		}
	}
	if err := cfg.Run.captureFlags(args); err != nil {
		return Config{}, err
	}
	return cfg, cfg.Validate()
}

func legacyValue(lookup func(string) (string, bool), name string) (string, bool) {
	// envconfig checks the prefixed key before the explicit tag.
	for _, prefix := range []string{"NVIDIANETWORK_", "NFD__", "DUMMY__"} {
		if strings.HasPrefix(name, strings.TrimSuffix(prefix, "_")) {
			if value, ok := lookup(prefix + name); ok {
				return value, true
			}
		}
	}
	return lookup(name)
}

func (r *Run) captureFlags(args []string) error {
	if len(args) == 0 {
		return nil
	}
	if args[0] != "--" {
		return errors.New("legacy Ginkgo overrides cannot be captured")
	}
	r.SuiteFlags = make(map[string]any)
	for _, arg := range args[1:] {
		name, raw, present := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		if !strings.HasPrefix(arg, "--") || !present {
			return errors.New("legacy suite flag requires --name=value for capture")
		}
		switch suiteFlags[name] {
		case "int":
			value, err := strconv.Atoi(raw)
			if err != nil {
				return fmt.Errorf("cannot capture flag %q", name)
			}
			r.SuiteFlags[name] = value
		case "csv":
			r.SuiteFlags[name] = raw
		case "bool":
			value, err := strconv.ParseBool(raw)
			if err != nil {
				return fmt.Errorf("cannot capture flag %q", name)
			}
			r.SuiteFlags[name] = value
		default:
			return fmt.Errorf("unsupported legacy suite flag %q", name)
		}
	}
	return nil
}

func (c *Config) Environment(inherited []string) ([]string, error) {
	env := make([]string, 0, len(inherited))
	for _, item := range inherited {
		name, _, _ := strings.Cut(item, "=")
		if strings.HasPrefix(name, "NVIDIAGPU_") || strings.HasPrefix(name, "NVIDIANETWORK_") ||
			strings.HasPrefix(name, "DRA_") || strings.HasPrefix(name, "NFD_") {
			continue
		}
		if name == "TEST_FEATURES" || strings.HasPrefix(name, "DUMMY_") || name == ObservationEnv ||
			name == ExpectedGPUCSVEnv || name == ExpectedNNOCSVEnv || name == ExpectedKernelEnv ||
			name == ExpectedGPUCatalogEnv || name == ExpectedNNOCatalogEnv || name == ExpectedPayloadEnv {
			continue
		}
		env = append(env, item)
	}
	for _, entry := range bindings(c) {
		value, err := entry.get()
		if err != nil {
			return nil, fmt.Errorf("cannot encode %s", entry.name)
		}
		env = setEnv(env, entry.name, value)
	}
	if c.Replay != nil {
		env = append(env, ExpectedGPUCSVEnv+"="+c.Replay.GPUCSV, ExpectedNNOCSVEnv+"="+c.Replay.NNOCSV,
			ExpectedKernelEnv+"="+c.Replay.GPUKernel, ExpectedPayloadEnv+"="+c.Replay.OpenShiftPayload,
			ExpectedGPUCatalogEnv+"="+c.Replay.GPUCatalogImage, ExpectedNNOCatalogEnv+"="+c.Replay.NNOCatalogImage)
	}
	return env, nil
}

func setEnv(env []string, key, value string) []string {
	return append(withoutEnv(env, key), key+"="+value)
}

func withoutEnv(env []string, key string) []string {
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], key+"=") {
			env = append(env[:i], env[i+1:]...)
		}
	}
	return env
}

// LoadProfile imports just the protected settings from the existing, trusted lab
// file. The public config names the profile while the launch environment gets
// its values. The profile is parsed as data, with no shell expansion.
func (c *Config) LoadProfile(directory string) error {
	if c.NNO == nil || c.NNO.Profile == "" {
		return nil
	}
	profile, err := readProfile(directory)
	if err != nil {
		return err
	}
	for _, entry := range bindings(c) {
		if entry.protected {
			current, err := entry.get()
			if err != nil || (current != "" && current != profile[entry.name]) {
				return errors.New("explicit protected NNO settings conflict with the selected profile")
			}
			if err := entry.set(profile[entry.name]); err != nil {
				return errors.New("invalid protected NNO profile setting")
			}
		}
	}
	return nil
}

func readProfile(directory string) (map[string]string, error) {
	if directory == "" {
		return nil, errors.New("set TEST_CONFIG_PROFILE_DIR to the directory containing nno-e2e-env")
	}
	file, err := os.Open(filepath.Join(directory, "nno-e2e-env"))
	if err != nil {
		return nil, errors.New("cannot open the nno-e2e-env profile")
	}
	defer func() { _ = file.Close() }()
	config := Config{NNO: &NNO{}}
	allowed := make(map[string]bool)
	for _, entry := range bindings(&config) {
		allowed[entry.name] = entry.protected
	}
	result := make(map[string]string)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		key, raw, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(scanner.Text()), "export "), "=")
		if !ok || !allowed[key] {
			continue
		}
		raw, _, _ = strings.Cut(strings.TrimSpace(raw), " #")
		raw = strings.TrimSpace(raw)
		switch {
		case len(raw) > 1 && raw[0] == '\'' && raw[len(raw)-1] == '\'':
			raw = raw[1 : len(raw)-1]
		case len(raw) > 1 && raw[0] == '"' && raw[len(raw)-1] == '"':
			raw = raw[1 : len(raw)-1]
		}
		if strings.ContainsAny(raw, "$`\\\"' \t") {
			return nil, fmt.Errorf("profile setting %s must be a literal value", key)
		}
		result[key] = raw
	}
	return result, scanner.Err()
}

func ProfileDirectory() string {
	if value := os.Getenv("TEST_CONFIG_PROFILE_DIR"); value != "" {
		return value
	}
	return os.Getenv("CLUSTER_PROFILE_DIR")
}

func (c Config) WithoutProfileValues(public bool, dir string) (Config, error) {
	if c.NNO == nil || (!public && c.NNO.Profile == "") {
		return c, nil
	}
	copied := *c.NNO
	c.NNO = &copied
	var protected []binding
	needsProfile := c.NNO.Profile != ""
	for _, entry := range bindings(&c) {
		if entry.protected {
			protected = append(protected, entry)
			value, err := entry.get()
			if err != nil {
				return Config{}, err
			}
			needsProfile = needsProfile || value != ""
		}
	}
	if !needsProfile {
		return c, nil
	}
	values, err := readProfile(dir)
	if err != nil {
		return Config{}, errors.New("protected NNO settings need a replayable lab profile")
	}
	for _, entry := range protected {
		value, err := entry.get()
		if err != nil || values[entry.name] != value {
			return Config{}, errors.New("effective protected NNO settings differ from the replay profile")
		}
		if err := entry.set(""); err != nil {
			return Config{}, err
		}
	}
	c.NNO.Profile = "nno-e2e-env"
	return c, nil
}
