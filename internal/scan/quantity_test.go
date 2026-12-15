package scan

import "testing"

func TestFormatCPU(t *testing.T) {
	t.Parallel()

	for in, want := range map[int64]string{Unset: "-", 0: "0", 5: "5m", 250: "250m", 1000: "1", 1500: "1500m", 4000: "4"} {
		if got := FormatCPU(in); got != want {
			t.Errorf("FormatCPU(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatMemory(t *testing.T) {
	t.Parallel()

	for in, want := range map[int64]string{
		Unset:            "-",
		0:                "0",
		512 * kibi:       "512Ki",
		128 * mebi:       "128Mi",
		2 * gibi:         "2Gi",
		tebi:             "1Ti",
		1_000_000_000:    "954Mi",
		300*mebi + 1:     "301Mi",
		20*mebi + 4*kibi: "21Mi",
		10180 * kibi:     "10Mi",
	} {
		if got := FormatMemory(in); got != want {
			t.Errorf("FormatMemory(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestRecommend(t *testing.T) {
	t.Parallel()

	req, lim := recommend(Resources{CPU: 3, Memory: 10 * mebi}, 15)
	if req != (Resources{MinCPU, MinMemory}) || lim != (Resources{Unset, MinMemory}) {
		t.Errorf("minimum: %+v %+v", req, lim)
	}

	req, lim = recommend(Resources{CPU: 1234, Memory: gibi}, 10)
	// 1Gi * 1.1 = 1126.4Mi, rounded up.
	if req != (Resources{1234, 1127 * mebi}) || lim != (Resources{Unset, 1127 * mebi}) {
		t.Errorf("%+v %+v", req, lim)
	}

	req, lim = recommend(UnsetResources, 15)
	if req != UnsetResources || lim != UnsetResources {
		t.Errorf("unset: %+v %+v", req, lim)
	}
}

func TestCoresToMillis(t *testing.T) {
	t.Parallel()

	for in, want := range map[float64]int64{0: 0, 0.1201: 121, 0.3: 300, 1.5: 1500, 0.0001: 1} {
		if got := coresToMillis(in); got != want {
			t.Errorf("coresToMillis(%g) = %d, want %d", in, got, want)
		}
	}
}
