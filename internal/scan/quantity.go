package scan

import (
	"math"
	"strconv"
)

const (
	kibi = 1024
	mebi = 1024 * kibi
	gibi = 1024 * mebi
	tebi = 1024 * gibi
)

// FormatCPU formats millicores like Kubernetes: 250m, 2, 1500m. Unset is "-".
func FormatCPU(millis int64) string {
	if millis == Unset {
		return "-"
	}

	if millis%1000 == 0 {
		return strconv.FormatInt(millis/1000, 10)
	}

	return strconv.FormatInt(millis, 10) + "m"
}

// FormatMemory formats bytes with a binary suffix: exact if the amount is a
// multiple of Mi (or Ki below 1Mi), else rounded up to Mi. Unset is "-".
func FormatMemory(b int64) string {
	switch {
	case b == Unset:
		return "-"
	case b == 0:
		return "0"
	case b%tebi == 0:
		return strconv.FormatInt(b/tebi, 10) + "Ti"
	case b%gibi == 0:
		return strconv.FormatInt(b/gibi, 10) + "Gi"
	case b%mebi == 0:
		return strconv.FormatInt(b/mebi, 10) + "Mi"
	case b%kibi == 0 && b < mebi:
		return strconv.FormatInt(b/kibi, 10) + "Ki"
	default:
		return strconv.FormatInt(ceilDiv(b, mebi), 10) + "Mi"
	}
}

func ceilDiv(a, b int64) int64 {
	return (a + b - 1) / b
}

// coresToMillis rounds cores up to whole millicores.
func coresToMillis(cores float64) int64 {
	return int64(math.Ceil(cores*1000 - 1e-9))
}
