// Command apicheck validates the hand-written OpenAPI 3.1 specs under
// api/openapi and proves they still match the HTTP routes each facade
// registers. It is deliberately stdlib-only so the CI contract gate has no
// dependency surface of its own.
//
// It checks:
//   - spec shape (OpenAPI 3.1.x, info, x-omnifoni-service, paths)
//   - every internal $ref resolves
//   - operationIds are present and globally unique
//   - every operation has a summary and at least one 2xx response
//   - path templates and declared path parameters agree
//   - every documented operation exists in the service's mux.HandleFunc
//     literals, and every registered route is documented
//
// It does not prove request/response payload shapes; the generated console
// types and the service tests cover those.
package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	specs := flag.String("specs", "api/openapi", "directory holding the OpenAPI JSON specs")
	services := flag.String("services", "services", "directory holding the Go services")
	flag.Parse()

	problems, err := Run(*specs, *services)
	if err != nil {
		fmt.Fprintf(os.Stderr, "apicheck: %v\n", err)
		os.Exit(1)
	}
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, "apicheck:", p)
	}
	if len(problems) > 0 {
		fmt.Fprintf(os.Stderr, "apicheck: %d problem(s)\n", len(problems))
		os.Exit(1)
	}
	fmt.Printf("apicheck: ok (%s vs %s)\n", *specs, *services)
}
