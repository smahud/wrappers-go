package soak

import (
	"time"
)

// SoakTestPresets provides predefined configurations for different test scenarios

// PresetProduction returns a production-grade soak test configuration
func PresetProduction() SoakTestConfig {
	return SoakTestConfig{
		Duration:           30 * time.Minute,
		Concurrency:        100,
		RampUpDuration:     2 * time.Minute,
		RequestMix: RequestMix{
			ChatCompletions:    0.20,
			ChatStreaming:      0.20,
			Responses:          0.15,
			ResponsesStreaming: 0.15,
			Messages:           0.10,
			MessagesStreaming:  0.10,
			Embeddings:         0.10,
		},
		EnableFailureInjection: true,
		FailureInjectionConfig: FailureInjectionConfig{
			ErrorRate:            0.01,
			TimeoutRate:          0.005,
			KeyExhaustionRate:    0.002,
			NetworkPartitionRate: 0.002,
			InjectInterval:       30 * time.Second,
		},
		MetricsInterval: 10 * time.Second,
		MinDuration:     5 * time.Minute,
	}
}

// PresetStress returns a high-stress soak test configuration
func PresetStress() SoakTestConfig {
	return SoakTestConfig{
		Duration:           10 * time.Minute,
		Concurrency:        200,
		RampUpDuration:     1 * time.Minute,
		RequestMix: RequestMix{
			ChatCompletions:    0.15,
			ChatStreaming:      0.25,
			Responses:          0.10,
			ResponsesStreaming: 0.20,
			Messages:           0.10,
			MessagesStreaming:  0.15,
			Embeddings:         0.05,
		},
		EnableFailureInjection: true,
		FailureInjectionConfig: FailureInjectionConfig{
			ErrorRate:            0.05,
			TimeoutRate:          0.02,
			KeyExhaustionRate:    0.01,
			NetworkPartitionRate: 0.01,
			InjectInterval:       15 * time.Second,
		},
		MetricsInterval: 5 * time.Second,
		MinDuration:     5 * time.Minute,
	}
}

// PresetFailureHeavy returns a configuration focused on failure handling
func PresetFailureHeavy() SoakTestConfig {
	return SoakTestConfig{
		Duration:           10 * time.Minute,
		Concurrency:        50,
		RampUpDuration:     30 * time.Second,
		RequestMix: RequestMix{
			ChatCompletions:    0.30,
			ChatStreaming:      0.20,
			Responses:          0.20,
			ResponsesStreaming: 0.15,
			Messages:           0.10,
			MessagesStreaming:  0.05,
			Embeddings:         0.0,
		},
		EnableFailureInjection: true,
		FailureInjectionConfig: FailureInjectionConfig{
			ErrorRate:            0.15,
			TimeoutRate:          0.10,
			KeyExhaustionRate:    0.05,
			NetworkPartitionRate: 0.05,
			InjectInterval:       10 * time.Second,
		},
		MetricsInterval: 5 * time.Second,
		MinDuration:     5 * time.Minute,
	}
}

// PresetStreamingFocus returns a configuration focused on streaming workloads
func PresetStreamingFocus() SoakTestConfig {
	return SoakTestConfig{
		Duration:           10 * time.Minute,
		Concurrency:        100,
		RampUpDuration:     1 * time.Minute,
		RequestMix: RequestMix{
			ChatCompletions:    0.10,
			ChatStreaming:      0.35,
			Responses:          0.05,
			ResponsesStreaming: 0.35,
			Messages:           0.05,
			MessagesStreaming:  0.10,
			Embeddings:         0.0,
		},
		EnableFailureInjection: true,
		FailureInjectionConfig: FailureInjectionConfig{
			ErrorRate:            0.02,
			TimeoutRate:          0.01,
			KeyExhaustionRate:    0.005,
			NetworkPartitionRate: 0.005,
			InjectInterval:       20 * time.Second,
		},
		MetricsInterval: 5 * time.Second,
		MinDuration:     5 * time.Minute,
	}
}

// PresetQuick returns a quick validation configuration
func PresetQuick() SoakTestConfig {
	return SoakTestConfig{
		Duration:           1 * time.Minute,
		Concurrency:        20,
		RampUpDuration:     10 * time.Second,
		RequestMix: RequestMix{
			ChatCompletions:    0.40,
			ChatStreaming:      0.20,
			Responses:          0.20,
			ResponsesStreaming: 0.10,
			Messages:           0.10,
			MessagesStreaming:  0.0,
			Embeddings:         0.0,
		},
		EnableFailureInjection: false,
		MetricsInterval:        2 * time.Second,
		MinDuration:            1 * time.Minute,
	}
}

// GetPreset returns a preset configuration by name
func GetPreset(name string) (SoakTestConfig, bool) {
	switch name {
	case "production":
		return PresetProduction(), true
	case "stress":
		return PresetStress(), true
	case "failure-heavy":
		return PresetFailureHeavy(), true
	case "streaming":
		return PresetStreamingFocus(), true
	case "quick":
		return PresetQuick(), true
	default:
		return SoakTestConfig{}, false
	}
}