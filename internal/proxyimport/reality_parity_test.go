package proxyimport

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"strconv"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"go.yaml.in/yaml/v3"
)

// The same REALITY node, written the way each import path receives it, must
// reach the core with the same configuration. A default set by one parser
// alone would let the paths drift apart again (#1260).
func TestImportPathsAgreeOnRealityNode(t *testing.T) {
	const (
		uuid = "0b1e2a3c-0000-4000-8000-000000000003"
		pbk  = "CQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		sid  = "0123456789abcdef"
	)
	dir := t.TempDir()
	writeSurge(t, dir, "reality.conf", `[Proxy]
relay = vless, r.example.com, 443, username=`+uuid+`, flow=xtls-rprx-vision, sni=www.example.org, reality-public-key=`+pbk+`, reality-short-id=`+sid+`
`)
	surge, _, err := surgeData(dir, "reality.conf")
	if err != nil {
		t.Fatal(err)
	}
	inputs := []struct {
		name string
		data []byte
	}{
		{"mihomo-yaml", []byte(`proxies:
  - {name: relay, type: vless, server: r.example.com, port: 443, uuid: ` + uuid + `, tls: true, servername: www.example.org, network: tcp, flow: xtls-rprx-vision, reality-opts: {public-key: ` + pbk + `, short-id: "` + sid + `"}, udp: true}
`)},
		{"share-link", []byte("vless://" + uuid + "@r.example.com:443?encryption=none&security=reality&sni=www.example.org&pbk=" + pbk + "&sid=" + sid + "&flow=xtls-rprx-vision&type=tcp#relay")},
		{"shadowrocket-link", []byte("vless://" + base64.StdEncoding.EncodeToString([]byte("auto:"+uuid+"@r.example.com:443")) + "?remarks=relay&tls=1&peer=www.example.org&pbk=" + pbk + "&sid=" + sid + "&xtls=2&udp=1")},
		{"surge", surge},
	}
	keys := []string{"type", "server", "port", "uuid", "tls", "servername", "flow", "client-fingerprint", "reality-opts", "udp"}
	var first string
	for _, in := range inputs {
		nodes, err := managedproxy.Parse(in.data, "src")
		if err != nil || len(nodes) != 1 {
			t.Fatalf("%s: %v %v", in.name, nodes, err)
		}
		picked := map[string]any{}
		for _, k := range keys {
			picked[k] = nodes[0].Config[k]
		}
		got, _ := json.Marshal(picked)
		if picked["client-fingerprint"] != "chrome" {
			t.Errorf("%s: client-fingerprint = %v", in.name, picked["client-fingerprint"])
		}
		if first == "" {
			first = string(got)
		} else if string(got) != first {
			t.Errorf("%s differs:\n got %s\nwant %s", in.name, got, first)
		}
	}
}

func TestRealityKeyExchangeSurvivesSubscriptionRefresh(t *testing.T) {
	const (
		uid    = "0b1e2a3c-0000-4000-8000-000000000003"
		pbk    = "CQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		option = "support-x25519mlkem768"
	)
	dir := t.TempDir()
	profile := t.TempDir()
	store, err := managedproxy.Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, false} {
		value := strconv.FormatBool(enabled)
		writeSurge(t, dir, "relay.conf", "[Proxy]\nrelay = vless, r.example.com, 443, username="+uid+", reality-public-key="+pbk+", reality-"+option+"="+value+"\n")
		surge, _, err := surgeData(dir, "relay.conf")
		if err != nil {
			t.Fatal(err)
		}
		for name, data := range map[string][]byte{
			"vless":        []byte("vless://" + uid + "@r.example.com:443?security=reality&pbk=" + pbk + "&" + option + "=" + value + "#relay"),
			"shadowrocket": []byte("vless://" + base64.StdEncoding.EncodeToString([]byte("auto:"+uid+"@r.example.com:443")) + "?remarks=relay&tls=1&pbk=" + pbk + "&" + option + "=" + value),
			"surge":        surge,
		} {
			t.Run(name+"/"+value, func(t *testing.T) {
				if err := store.Import(name, "", data, name, 0, ""); err != nil {
					t.Fatal(err)
				}
				for _, src := range store.Sources {
					if src.ID == name {
						store.Selected = src.Nodes[0].ID
					}
				}
				if err := store.Save(profile); err != nil {
					t.Fatal(err)
				}
				saved, err := managedproxy.Load(profile)
				if err != nil {
					t.Fatal(err)
				}
				if os.Getenv("CAGE_PROXY_INTEGRATION") == "1" {
					if err := managedproxy.Validate(t.Context(), profile, saved); err != nil {
						t.Fatal(err)
					}
				}
				config, err := saved.Runtime(profile)
				if err != nil {
					t.Fatal(err)
				}
				var output struct{ Proxies []map[string]any }
				if err := yaml.Unmarshal(config, &output); err != nil {
					t.Fatal(err)
				}
				for _, node := range output.Proxies {
					if node["name"] != saved.Selected {
						continue
					}
					opts, _ := node["reality-opts"].(map[string]any)
					if opts[option] != enabled {
						t.Errorf("runtime %s = %v, want %v", option, opts[option], enabled)
					}
					return
				}
				t.Fatal("missing selected node in runtime")
			})
		}
	}
}
