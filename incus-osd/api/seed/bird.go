package seed

// Bird represents the BIRD seed file.
type Bird struct {
	Version string `json:"version" yaml:"version"`

	// Raw bird.conf contents, validated with "bird -p" and applied on first start.
	Config string `json:"config" yaml:"config"`
}
