package resources

import (
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

const CPUPeriod uint64 = 100000

var cpuPattern = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?$`)

type Limits struct {
	MemoryBytes int64
	CPUQuota    int64
}

// Parse converts the user-facing memory and CPU values into OCI cgroup limits.
func Parse(memory, cpus string) (Limits, error) {
	var result Limits
	if memory != "" {
		bytes, err := parseMemory(memory)
		if err != nil {
			return Limits{}, err
		}
		result.MemoryBytes = bytes
	}
	if cpus != "" {
		if !cpuPattern.MatchString(cpus) {
			return Limits{}, fmt.Errorf("CPU limit %q must be a positive decimal number", cpus)
		}
		value, ok := new(big.Rat).SetString(cpus)
		if !ok || value.Sign() <= 0 {
			return Limits{}, fmt.Errorf("CPU limit %q must be greater than zero", cpus)
		}
		quota := new(big.Rat).Mul(value, new(big.Rat).SetInt64(int64(CPUPeriod)))
		if !quota.IsInt() || !quota.Num().IsInt64() || quota.Num().Sign() <= 0 {
			return Limits{}, fmt.Errorf("CPU limit %q is too small or too large for the supported period", cpus)
		}
		result.CPUQuota = quota.Num().Int64()
	}
	return result, nil
}

func parseMemory(value string) (int64, error) {
	units := map[string]int64{"": 1, "B": 1, "Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40}
	unit := ""
	for _, candidate := range []string{"Ki", "Mi", "Gi", "Ti", "B"} {
		if strings.HasSuffix(value, candidate) {
			unit = candidate
			value = strings.TrimSuffix(value, candidate)
			break
		}
	}
	if value == "" {
		return 0, fmt.Errorf("memory limit must be a positive byte count with optional B, Ki, Mi, Gi, or Ti suffix")
	}
	amount, err := strconv.ParseInt(value, 10, 64)
	if err != nil || amount <= 0 || amount > int64(^uint64(0)>>1)/units[unit] {
		return 0, fmt.Errorf("invalid or out-of-range memory limit")
	}
	return amount * units[unit], nil
}
