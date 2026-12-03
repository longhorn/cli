package longhorn

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGetVolumeNameFromV2ReplicaName(t *testing.T) {
	for testName, testCase := range map[string]struct {
		replicaName string
		expected    string
	}{
		"replica name":                  {"test-1-r-b877a664", "test-1"},
		"volume name containing -r-":    {"vol-r-1-r-b877a664", "vol-r-1"},
		"pvc volume name":               {"pvc-48a6457d-585e-423b-b530-bbc68a5f948a-r-0e2603a7", "pvc-48a6457d-585e-423b-b530-bbc68a5f948a"},
		"v1 replica directory name":     {"pvc-48a6457d-585e-423b-b530-bbc68a5f948a-0e2603a7", ""},
		"replica snapshot lvol name":    {"test-1-r-b877a664-snap-snap1", ""},
		"replica rebuilding lvol name":  {"test-1-r-b877a664-rebuilding", ""},
		"too short replica name suffix": {"test-1-r-b877a66", ""},
		"empty volume name":             {"-r-b877a664", ""},
		"empty name":                    {"", ""},
	} {
		t.Run(testName, func(t *testing.T) {
			assert.Equal(t, testCase.expected, GetVolumeNameFromV2ReplicaName(testCase.replicaName))
		})
	}
}
