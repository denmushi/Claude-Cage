package workbench

import (
	"net/http"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"
)

// Outside a container each connection to the browser controller is an SSH
// session of its own. The side that drops an idle connection first decides
// how long one lasts: when it is the controller, the workbench opens a new
// session for nearly every request and can lose one sent as the old
// connection closes.
func TestBrowserControllerOutlastsTheWorkbenchsIdleConnections(t *testing.T) {
	source, err := os.ReadFile("../cage/browser-agent.mjs")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^server\.keepAliveTimeout = (\d+);$`).FindSubmatch(source)
	if match == nil {
		t.Fatal("the browser controller leaves its idle connections to Node's default of 5 seconds")
	}
	milliseconds, _ := strconv.Atoi(string(match[1]))
	controller := time.Duration(milliseconds) * time.Millisecond
	client := newBrowserClient(t.Context())
	t.Cleanup(client.close)
	workbench := client.http.Transport.(*http.Transport).IdleConnTimeout
	if workbench <= 0 || controller < workbench+10*time.Second {
		t.Fatalf("the controller keeps an idle connection for %s, the workbench for %s", controller, workbench)
	}
	// Node gives up on a request whose headers take longer than this.
	if controller >= 60*time.Second {
		t.Fatalf("an idle connection kept for %s outlives Node's 60 seconds for request headers", controller)
	}
}
