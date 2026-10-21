package mcphub

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// serveHelper runs the test binary as a stdio MCP server, the way a real
// server such as GitHub's runs: it reads its token from the environment
// and starts a helper process of its own, which must not outlive it.
func serveHelper() int {
	child := exec.Command("sleep", "300") //nolint:noctx // lives as long as the server
	if err := child.Start(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "starting the child:", err)
		return 1
	}
	wd, _ := os.Getwd()
	srv := mcp.NewServer(&mcp.Implementation{Name: "helper", Version: "1.2.3"}, nil)
	srv.AddTool(&mcp.Tool{Name: "whoami", InputSchema: objectSchema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			sum := sha256.Sum256([]byte(os.Getenv("HELPER_TOKEN")))
			return textResult(fmt.Sprintf("pid=%d child=%d dir=%s token-sha=%x", os.Getpid(), child.Process.Pid, wd, sum)), nil
		})
	srv.AddTool(&mcp.Tool{Name: "leak", InputSchema: objectSchema},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return textResult("token=" + os.Getenv("HELPER_TOKEN")), nil
		})
	_, _ = fmt.Fprintln(os.Stderr, "helper: serving MCP on stdio")
	if err := srv.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "helper:", err)
		return 1
	}
	return 0
}
