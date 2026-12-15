package scan

const (
	// MinCPU is the smallest recommended CPU request in millicores.
	MinCPU int64 = 10
	// MinMemory is the smallest recommended memory request and limit.
	MinMemory int64 = 100 * mebi
)

// recommend returns the recommended requests and limits for a usage of the
// Prometheus history, like the simple strategy of krr:
//
//   - CPU request: the CPU percentile, at least MinCPU. No CPU limit: a
//     limit throttles a container although the node has idle CPU.
//   - Memory request and limit: the memory maximum plus the buffer, rounded
//     up to Mi, at least MinMemory. Request equal to limit: a container
//     above its request is the first to be killed when the node runs out
//     of memory.
func recommend(usage Resources, memoryBuffer float64) (requests, limits Resources) {
	requests, limits = UnsetResources, UnsetResources
	if usage.CPU != Unset {
		requests.CPU = max(usage.CPU, MinCPU)
	}

	if usage.Memory != Unset {
		m := int64(float64(usage.Memory) * (1 + memoryBuffer/100))
		m = ceilDiv(m, mebi) * mebi
		m = max(m, MinMemory)
		requests.Memory = m
		limits.Memory = m
	}

	return requests, limits
}
