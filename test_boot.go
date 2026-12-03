package main
import (
	"fmt"
	"os"
	"github.com/smahud/wrappers-go/internal/envfile"
)
func main() {
	environ := os.Environ()
	spec := envfile.BootSpec{
		Defaults: []string{".env"},
		Dialect:  envfile.DialectDotenv,
	}
	result := envfile.Boot(environ, spec)
	fmt.Printf("Skipped: %v\n", result.Skipped)
	fmt.Printf("Loaded: %v\n", result.Loaded)
	fmt.Printf("Problems: %v\n", result.Problems)
	if result.View != nil {
		fmt.Printf("NVIDIA_API_KEY_1: %s\n", result.View.Get("NVIDIA_API_KEY_1"))
		fmt.Printf("BEARER_TOKEN: %s\n", result.View.Get("BEARER_TOKEN"))
	}
}
