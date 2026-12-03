// Parity: nvidia-python/src/main.py:5441-5455 | NVIDIA-001, NVIDIA-048, NVIDIA-049, DEPLOY-027, CONTRACT-004
package main

import (
	"os"

	"github.com/smahud/wrappers-go/internal/svc/nvidia"
)

func main() {
	os.Exit(nvidia.Run())
}
