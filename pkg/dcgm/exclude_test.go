package dcgm

import "testing"

func TestTimeFromUnixFloatPreservesFractionalSeconds(t *testing.T) {
	notBefore := timeFromUnixFloat(1_700_000_000.400)
	oldSample := timeFromUnixFloat(1_700_000_000.300)
	freshSample := timeFromUnixFloat(1_700_000_000.700)

	if !oldSample.Before(notBefore) {
		t.Fatalf("sample at N+0.300s should be old relative to notBefore N+0.400s")
	}
	if freshSample.Before(notBefore) {
		t.Fatalf("sample at N+0.700s should be fresh relative to notBefore N+0.400s")
	}
}

func TestPickExcludedDefaultSelector(t *testing.T) {
	fbUsed := `{__name__=~"DCGM_FI_DEV_FB_USED.*"}`
	power := `{__name__=~"DCGM_FI_DEV_(POWER_USAGE.*|BOARD_POWER_WATTS)"}`

	observed := map[string]bool{
		`{__name__=~"DCGM_FI_DEV_GPU_UTIL.*"}`: true,
		tempExposureQuery:                      true,
		power:                                  true,
		fbUsed:                                 true,
	}
	got := pickExcludedDefaultSelector(observed)
	if got != power {
		t.Fatalf("pickExcludedDefaultSelector() = %q, want first non-TEMP/UTIL family %q", got, power)
	}

	onlyOverlap := map[string]bool{
		`{__name__=~"DCGM_FI_DEV_GPU_UTIL.*"}`: true,
		tempExposureQuery:                      true,
	}
	if got := pickExcludedDefaultSelector(onlyOverlap); got != "" {
		t.Fatalf("pickExcludedDefaultSelector() = %q, want empty when only TEMP/UTIL observed", got)
	}
}
