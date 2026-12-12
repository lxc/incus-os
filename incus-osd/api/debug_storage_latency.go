package api

// DebugStorageLatencyBucket represents the number of requests which completed within a latency bound.
// The bound is in microseconds, with zero standing for no upper bound.
type DebugStorageLatencyBucket struct {
	UpTo  int `json:"up_to" yaml:"up_to"`
	Count int `json:"count" yaml:"count"`
}

// DebugStorageLatencyOperation represents the device latency of a type of request, in microseconds.
type DebugStorageLatencyOperation struct {
	Operation string                      `json:"operation" yaml:"operation"`
	Count     int                         `json:"count"     yaml:"count"`
	Average   int                         `json:"average"   yaml:"average"`
	Minimum   int                         `json:"minimum"   yaml:"minimum"`
	Maximum   int                         `json:"maximum"   yaml:"maximum"`
	P50       int                         `json:"p50"       yaml:"p50"`
	P95       int                         `json:"p95"       yaml:"p95"`
	P99       int                         `json:"p99"       yaml:"p99"`
	Histogram []DebugStorageLatencyBucket `json:"histogram" yaml:"histogram"`
}

// DebugStorageLatency represents the latency of the requests sent to a block device over a sampling duration.
//
// swagger:model
type DebugStorageLatency struct {
	Device     string                         `json:"device"     yaml:"device"`
	Duration   int                            `json:"duration"   yaml:"duration"`
	Operations []DebugStorageLatencyOperation `json:"operations" yaml:"operations"`
}
