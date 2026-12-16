package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"os"
	"path/filepath"
)

var (
	checkProxyInterfaceBinding = managedproxy.CheckInterfaceBinding
	probeProxyExitIP           = cage.ProbeExitIP
)

func checkProxyTransport(ctx context.Context, profile string, cfg cage.Config) error {
	if err := checkProxyInterfaceBinding(ctx, profile); err != nil && !errors.Is(err, os.ErrNotExist) {
		var stale *managedproxy.StaleInterfaceError
		if errors.As(err, &stale) {
			return fmt.Errorf("%w（可运行 cage proxy-start 重新绑定）", err)
		}
		return err
	}
	_, err := probeProxyExitIP(ctx, cfg)
	return err
}

func proxyCommand(command, profile string, cfg cage.Config) error {
	if command == "proxy-stop" {
		if err := closeManagedGates(profile); err != nil {
			return err
		}
		return managedproxy.Stop(profile)
	}
	p, err := managedproxy.Applied(profile, cfg.ProxyURL, cfg.ProxyRevision)
	if errors.Is(err, managedproxy.ErrLocalProxyNode) {
		closeErr := closeManagedGates(profile)
		_, runtimeErr := managedproxy.BoundInterface(filepath.Join(managedproxy.Dir(profile), "config.yaml"))
		if errors.Is(runtimeErr, managedproxy.ErrLocalProxyNode) {
			return errors.Join(err, closeErr, managedproxy.Stop(profile))
		}
		return errors.Join(err, closeErr)
	}
	if err != nil {
		return err
	}
	name, err := managedproxy.EgressInterface(context.Background(), profile)
	if err != nil {
		_ = closeManagedGates(profile)
		return err
	}
	if managedproxy.BindingMatches(filepath.Join(managedproxy.Dir(profile), "config.yaml"), name) && managedproxy.Running(context.Background(), profile, p) {
		return nil
	}
	if err = closeManagedGates(profile); err != nil {
		return err
	}
	p.Revision = managedproxy.Token()
	p.GuestDNS, p.BootstrapDNS = cfg.DNSEndpoints(), cfg.BootstrapEndpoints()
	cfg.ProxyRevision = p.Revision
	if err = p.Save(profile); err != nil {
		return err
	}
	path := os.Getenv(cage.ConfigEnv)
	if path == "" {
		path = filepath.Join(profile, "config.json")
	}
	data, _ := json.MarshalIndent(cfg, "", "  ")
	if err = managedproxy.Write(path, data); err != nil {
		return err
	}
	files, err := managedGateFiles(profile)
	if err != nil {
		return err
	}
	for _, file := range files {
		if client, e := cage.OpenGateClient(filepath.Dir(file)); e == nil {
			if _, e = client.Status(context.Background()); e == nil {
				if _, e = client.SyncProxyRevision(context.Background()); e != nil {
					return e
				}
			}
		}
	}
	return managedproxy.Start(context.Background(), profile, p)
}

func closeManagedGates(profile string) error {
	files, err := managedGateFiles(profile)
	if err != nil {
		return err
	}
	for _, file := range files {
		if client, e := cage.OpenGateClient(filepath.Dir(file)); e == nil {
			if _, e = client.Status(context.Background()); e == nil {
				if _, e = client.Close(context.Background(), "代理核心停止或重启，等待重新检测"); e != nil {
					return e
				}
			}
		}
	}
	return nil
}

func managedGateFiles(profile string) ([]string, error) {
	files, _ := filepath.Glob(filepath.Join(profile, "state", "lima", "*", "cage-gate.json"))
	containers, _ := filepath.Glob(filepath.Join(profile, "state", "container", "*", "cage-gate.json"))
	files = append(files, containers...)
	return files, nil
}
