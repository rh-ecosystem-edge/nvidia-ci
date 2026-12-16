package dcgm

import "testing"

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
