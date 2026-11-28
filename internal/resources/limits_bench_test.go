package resources

import "testing"

func BenchmarkParseResourceLimits(b *testing.B) {
	cases := []struct {
		name   string
		memory string
		cpus   string
	}{
		{name: "MemoryAndCPU", memory: "256Mi", cpus: "1.0"},
		{name: "SmallFractionalCPU", memory: "64Mi", cpus: "0.5"},
		{name: "MemoryOnly", memory: "1Gi"},
	}

	for _, testCase := range cases {
		b.Run(testCase.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := Parse(testCase.memory, testCase.cpus); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
