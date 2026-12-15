package nodepool

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/containerservice/armcontainerservice/v6"
	"github.com/spf13/cobra"
)

// parseAdd runs the real flag set (under a root with --subscription) on args.
func parseAdd(t *testing.T, args ...string) (addOptions, error) {
	t.Helper()
	root := &cobra.Command{Use: "az"}
	root.PersistentFlags().String("subscription", "", "")
	root.AddCommand(NewNodePoolCommand())
	cmd, rest, err := root.Find(append([]string{"nodepool", "add"}, args...))
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.ParseFlags(rest); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	return parseAddFlags(cmd)
}

// putBody sends buildAgentPool through the SDK and returns the PUT body's properties.
func putBody(t *testing.T, o addOptions) map[string]any {
	t.Helper()
	var body []byte
	rec := &bodyTransport{onReq: func(r *http.Request) { body, _ = io.ReadAll(r.Body) }}
	client, err := armcontainerservice.NewAgentPoolsClient("sub", fakeCred{}, &arm.ClientOptions{
		ClientOptions: policy.ClientOptions{Transport: rec},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.BeginCreateOrUpdate(context.Background(), "rg", "cluster", "pool", buildAgentPool(o), nil); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Properties map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	return doc.Properties
}

type bodyTransport struct{ onReq func(*http.Request) }

func (b *bodyTransport) Do(req *http.Request) (*http.Response, error) {
	b.onReq(req)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}")), Request: req, Header: http.Header{}}, nil
}

func TestAddFlagsUserCommand(t *testing.T) {
	o, err := parseAdd(t, "--subscription", "sub-1", "-g", "rg", "--cluster-name", "c", "-n", "tmprescue",
		"--mode", "User", "-c", "1", "--node-vm-size", "Standard_F16als_v6", "--kubernetes-version", "1.35.6", "--no-wait")
	if err != nil {
		t.Fatal(err)
	}
	want := addOptions{clusterName: "c", nodepoolName: "tmprescue", resourceGroup: "rg", subscription: "sub-1",
		nodeCount: 1, vmSize: "Standard_F16als_v6", mode: "User", kubernetesVersion: "1.35.6", noWait: true}
	if o != want {
		t.Errorf("got %+v, want %+v", o, want)
	}
}

func TestAddFlagShorthands(t *testing.T) {
	o, err := parseAdd(t, "-s", "Standard_D4s_v5", "-k", "1.34.1", "-c", "5", "--mode", "System")
	if err != nil {
		t.Fatal(err)
	}
	if o.vmSize != "Standard_D4s_v5" || o.kubernetesVersion != "1.34.1" || o.nodeCount != 5 || o.mode != "System" {
		t.Errorf("got %+v", o)
	}
}

func TestAddFlagDefaults(t *testing.T) {
	o, err := parseAdd(t)
	if err != nil {
		t.Fatal(err)
	}
	if o.mode != "User" || o.nodeCount != 3 || o.kubernetesVersion != "" || o.noWait || o.subscription != "" {
		t.Errorf("got %+v", o)
	}
}

func TestAddModeRejectsOtherValues(t *testing.T) {
	for _, m := range []string{"user", "Gateway", ""} {
		if _, err := parseAdd(t, "--mode", m); err == nil {
			t.Errorf("--mode %q: want error", m)
		}
	}
}

func TestAddBodyMode(t *testing.T) {
	for _, m := range []string{"System", "User"} {
		if got := putBody(t, addOptions{mode: m})["mode"]; got != m {
			t.Errorf("mode = %v, want %s", got, m)
		}
	}
}

func TestAddBodyKubernetesVersion(t *testing.T) {
	if got := putBody(t, addOptions{mode: "User", kubernetesVersion: "1.35.6"})["orchestratorVersion"]; got != "1.35.6" {
		t.Errorf("orchestratorVersion = %v, want 1.35.6", got)
	}
	if _, ok := putBody(t, addOptions{mode: "User"})["orchestratorVersion"]; ok {
		t.Error("orchestratorVersion must be absent when --kubernetes-version is unset")
	}
}

func TestAddBodyCountAndVMSize(t *testing.T) {
	p := putBody(t, addOptions{mode: "User", nodeCount: 1, vmSize: "Standard_F16als_v6"})
	if p["count"] != float64(1) || p["vmSize"] != "Standard_F16als_v6" {
		t.Errorf("properties = %v", p)
	}
}
