package workbench

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

var (
	validateProxyCore    = managedproxy.Validate
	startProxyCore       = managedproxy.Start
	stopProxyCore        = managedproxy.Stop
	fetchProxySource     = managedproxy.Fetch
	proxyCorePath        = managedproxy.CorePath
	readRelayGroupActive = func(ctx context.Context, profile, groupName string) string {
		var pg struct {
			Now string `json:"now"`
		}
		if err := managedproxy.API(ctx, profile, "GET", "/proxies/"+url.PathEscape(groupName), nil, &pg); err != nil {
			return ""
		}
		return pg.Now
	}
)

type proxyInput struct {
	ID           string                  `json:"id"`
	Name         string                  `json:"name"`
	URL          string                  `json:"url"`
	Content      string                  `json:"content"`
	Interval     int                     `json:"interval_hours"`
	HostDownload bool                    `json:"host_download"`
	NodeID       string                  `json:"node_id"`
	NodeIDs      []string                `json:"node_ids"`
	Hops         []managedproxy.RouteHop `json:"hops"`
	Port         int                     `json:"port"`
	Server       string                  `json:"server"`
	ServerPort   int                     `json:"server_port"`
	RealityMLKEM string                  `json:"reality_mlkem"`
	// Action may repeat the operation named by the request path, which
	// scripted callers tend to send (#763); a different value is rejected.
	Action string `json:"action"`
	// ConfirmRefresh identifies the failed job whose subscription was reviewed.
	ConfirmRefresh string `json:"confirm_refresh"`
}

// Keep only the last manually requested conflicting refresh in memory. Its
// subscription can contain node credentials and must not be sent to the UI.
type pendingProxyRefresh struct {
	jobID, sourceID, sourceURL, revision string
	localHandle                          string // Only import-local may confirm a snapshot read from the host.
	updated                              time.Time
	data                                 []byte
	usage                                string
}

func (s *Server) proxyStatus(w http.ResponseWriter, r *http.Request) {
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		requestError(w, err)
		return
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		requestError(w, err)
		return
	}
	blocked := p.BlockedNodes()
	sources := []any{}
	for _, src := range p.Sources {
		nodes := []any{}
		for _, n := range src.Nodes {
			node := map[string]any{"id": n.ID, "name": n.Name, "type": n.Type}
			if n.SupportsRealityMLKEM() {
				mode := "source"
				if n.RealityMLKEM != nil {
					mode = "off"
					if *n.RealityMLKEM {
						mode = "on"
					}
				}
				node["reality_mlkem"] = mode
			}
			if src.URL == "" {
				// Local nodes can be edited in place, so the form shows their
				// address. Credentials and other options are never returned.
				if host, port, ok := n.SingleAddress(); ok {
					node["server"], node["port"] = host, port
				} else {
					node["multiple_endpoints"] = true
				}
			}
			if n.NeedsRelay() {
				node["relay_required"] = true
			}
			if reason := blocked[n.ID]; reason != "" {
				node["blocked_reason"] = reason
			}
			nodes = append(nodes, node)
		}
		host := ""
		if u, e := url.Parse(src.URL); e == nil {
			host = u.Hostname()
		}
		sources = append(sources, map[string]any{"id": src.ID, "name": src.Name, "remote": src.URL != "", "host": host, "interval_hours": src.Interval, "updated_at": src.Updated, "error": src.Error, "usage": src.Usage, "nodes": nodes, "skipped": src.Skipped})
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	_, appliedErr := managedproxy.Applied(s.profile, cfg.ProxyURL, cfg.ProxyRevision)
	active := appliedErr == nil
	running := managedproxy.Running(ctx, s.profile, p)
	state, label := "unconfigured", "尚未配置"
	_, selected := p.Find(p.Selected)
	if selected {
		state, label = "unapplied", "尚未应用"
	}
	if active {
		state, label = "stopped", "代理已停止"
		if running {
			state, label = "prepared", "待启动环境"
			if s.vmRunning() {
				state, label = "paused", "外网未放行"
				if client, e := s.gateClient(); e == nil {
					if gate, e := client.Status(ctx); e == nil {
						if gate.Mode == cage.GateChecking {
							state, label = "checking", "正在检查"
						} else if gate.Mode == cage.GateOpen && gate.Report != nil && gate.Report.Authorizes(gate.RunID, cfg.Fingerprint(), time.Now()) == nil && time.Now().Before(gate.Until) {
							state, label = "ready", "已联网"
						}
					}
				}
			}
		}
	}
	var version struct {
		Version string `json:"version"`
	}
	if running {
		_ = managedproxy.API(ctx, s.profile, "GET", "/version", nil, &version)
	}
	_, coreErr := proxyCorePath()
	coreError := ""
	if coreErr != nil {
		coreError = coreErr.Error()
	}
	route, routeErr := p.Route()
	if route == nil {
		route = append([]string{}, p.Chain...)
	}
	routeHops, hopErr := p.ResolveRoute()
	if hopErr != nil {
		routeHops = make([]managedproxy.ResolvedHop, 0, len(p.RouteHops))
		for _, hop := range p.RouteHops {
			routeHops = append(routeHops, managedproxy.ResolvedHop{NodeID: hop.NodeID, Relay: hop.Relay})
		}
		if len(routeHops) == 0 && len(route) > 0 {
			for _, id := range route {
				routeHops = append(routeHops, managedproxy.ResolvedHop{NodeID: id})
			}
		}
	} else if running {
		for i := range routeHops {
			if routeHops[i].Relay != nil && routeHops[i].GroupName != "" {
				routeHops[i].ActiveNodeID = readRelayGroupActive(ctx, s.profile, routeHops[i].GroupName)
			}
		}
	}
	routeError := ""
	if routeErr != nil && selected {
		routeError = routeErr.Error()
		if errors.Is(routeErr, managedproxy.ErrLocalProxyNode) {
			state, label = "migration_required", "需要迁移代理节点"
		}
	} else if state == "stopped" {
		last := s.jobs.snapshot()
		if last.Kind == "proxy" && last.stoppedProxyRevision == p.Revision && p.Revision != "" {
			routeError = last.Error
		}
	}
	port := p.Port
	if p.AutoPort && p.Revision == "" {
		port = 0
	}
	jsonReply(w, map[string]any{"route": route, "route_hops": routeHops, "route_error": routeError, "sources": sources, "selected": p.Selected, "port": port, "running": running, "active": active, "state": state, "state_label": label, "network_open": state == "ready", "core_available": coreErr == nil, "core_error": coreError, "version": version.Version, "revision": p.Revision, "bootstrap_dns": strings.Join(p.NodeResolvers(), "、"), "udp_blocked": true, "ipv6_blocked": true})
}
func (s *Server) proxyMutation(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("action") == "import-local" && !s.requireLocalConfigAccess(w, r) {
		return
	}
	var input proxyInput
	if !readJSON(w, r, &input, 12<<20) {
		return
	}
	action := r.PathValue("action")
	allowed := map[string]bool{"import": true, "import-local": true, "refresh": true, "edit": true, "edit-node": true, "delete": true, "select": true, "restart": true, "stop": true, "route": true}
	if !allowed[action] {
		http.NotFound(w, r)
		return
	}
	if input.Action != "" && input.Action != action {
		http.Error(w, "字段 action 与请求路径不一致：此接口执行 "+action+"，可省略 action", http.StatusBadRequest)
		return
	}
	if err := checkProxyInput(action, input); err != nil {
		w.Header().Set("X-Cage-Recovery", agentCapabilitiesRecovery)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if proxyCoreActions[action] {
		if _, err := proxyCorePath(); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
	}
	s.mu.Lock()
	pauseVersion := s.safety.pauseVersion
	s.mu.Unlock()
	s.launchRequest(w, r, "proxy", func() error { return s.changeProxy(action, input, &pauseVersion) })
}

// Every operation that validates or starts the bundled core fails before a job
// is queued when the core is missing; delete, edit and stop still work.
var proxyCoreActions = map[string]bool{"import": true, "import-local": true, "refresh": true, "edit-node": true, "select": true, "restart": true, "route": true}

// checkProxyInput rejects malformed input synchronously, so API callers get a
// 4xx instead of an accepted job that fails. Messages already shown by the
// workbench keep their wording, and translation. Checks against saved sources
// and nodes stay in changeProxy, which runs serialized with other operations.
func checkProxyInput(action string, in proxyInput) error {
	if in.ConfirmRefresh != "" && (action != "refresh" && action != "import-local" || in.Content != "" || in.URL != "" || in.HostDownload) {
		return errors.New("确认更新时仅需提供来源 id 和首次更新的作业 confirm_refresh")
	}
	switch action {
	case "import":
		if in.ID != "" {
			return errors.New("proxy.import 不按 id 导入：GET /api/proxy/local-configs 列出的配置只能在本机 Cage 窗口中导入；请在 content 中提供整份配置，或在 url 中提供订阅链接")
		}
		if name := strings.TrimSpace(in.Name); name == "" || len(name) > 100 {
			return errors.New("请填写 1–100 字节的来源名称")
		}
		if in.Interval < 0 || in.Interval > 168 {
			return errors.New("更新间隔应为 0–168 小时，0 表示手动更新")
		}
		if in.URL == "" && strings.TrimSpace(in.Content) == "" {
			return errors.New("缺少 content 或 url：content 填写整份 Clash/Mihomo 配置或节点分享链接文本，url 填写 HTTPS 订阅链接")
		}
		if in.URL != "" && !subscriptionURL(in.URL) {
			return errors.New("订阅需要完整的 HTTPS 网址，不支持地址内用户名和密码")
		}
		if len(in.Content) > managedproxy.MaxImport {
			return errors.New("配置为空或超过 8 MiB")
		}
	case "import-local":
		if in.ID == "" {
			return errors.New("缺少 id：请填写 GET /api/proxy/local-configs 返回的配置 id")
		}
	case "refresh", "edit", "edit-node", "delete":
		if in.ID == "" {
			return errors.New("缺少 id：请填写 proxy.status 返回的来源 id")
		}
		if len(in.Content) > managedproxy.MaxImport {
			return errors.New("配置为空或超过 8 MiB")
		}
		if action == "edit" {
			if strings.TrimSpace(in.Name) == "" || len(in.Name) > 100 || in.Interval < 0 || in.Interval > 168 {
				return errors.New("名称或更新间隔无效")
			}
			if in.URL != "" && !subscriptionURL(in.URL) {
				return errors.New("订阅需要完整的 HTTPS 网址")
			}
		}
		if action == "edit-node" {
			if in.NodeID == "" {
				return errors.New("缺少 node_id：请填写 proxy.status 返回的节点 ID")
			}
			switch in.RealityMLKEM {
			case "":
			case "source", "on", "off":
				if in.Server == "" && in.ServerPort == 0 {
					return nil
				}
			default:
				return errors.New("reality_mlkem 只能选择 source、on 或 off")
			}
			if _, err := managedproxy.NormalizeNodeAddress(in.Server, in.ServerPort); err != nil {
				return err
			}
		}
	case "select":
		if len(in.NodeIDs) > 0 || len(in.Hops) > 0 {
			return errors.New("proxy.select 只接受 node_id；多跳代理链请使用 proxy.route 的 node_ids 或 hops")
		}
		if in.NodeID == "" {
			return errors.New("缺少 node_id：请填写 proxy.status 返回的节点 ID")
		}
	case "route":
		if in.NodeID != "" {
			return errors.New("proxy.route 只接受 node_ids 或 hops：按入口到最终出口的顺序填写节点 ID 或中转组")
		}
		if len(in.NodeIDs) > 0 && len(in.Hops) > 0 {
			return errors.New("node_ids 与 hops 只能填写一个")
		}
		if len(in.NodeIDs) == 0 && len(in.Hops) == 0 {
			return errors.New("请至少选择一个最终出口")
		}
		if len(in.Hops) > 0 {
			if in.Hops[len(in.Hops)-1].Relay != nil {
				return errors.New("最终出口必须为单个固定节点，不能使用自动切换组")
			}
			for _, hop := range in.Hops {
				hasNode := hop.NodeID != ""
				hasRelay := hop.Relay != nil
				if hasNode == hasRelay {
					return errors.New("代理链配置无效，请重新配置代理")
				}
				if hasRelay {
					if hop.Relay.Strategy != managedproxy.RelayStrategyFallback && hop.Relay.Strategy != managedproxy.RelayStrategyURLTest {
						return errors.New("自动切换中转策略无效，请选择故障转移或最低延迟")
					}
					hasSource := strings.TrimSpace(hop.Relay.SourceID) != ""
					hasNodes := len(hop.Relay.NodeIDs) > 0
					if hasSource == hasNodes {
						return errors.New("自动切换中转组需要指定来源或自选节点列表")
					}
				}
			}
		}
	}
	if (action == "select" || action == "restart" || action == "route") && in.Port != 0 && (in.Port < 1024 || in.Port > 65535) {
		return errors.New("代理端口应为 1024–65535")
	}
	return nil
}

func subscriptionURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}

var errSubscriptionNeedsHostDownload = errors.New("还没有已应用的 Cage 代理，无法经代理下载订阅；首次导入请勾选“通过主机网络下载这份订阅”（Agent 接口传 host_download: true），或粘贴订阅内容导入")

func (s *Server) subscriptionClient(host bool) (*http.Client, error) {
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		return nil, err
	}
	if host {
		return managedproxy.BootstrapClientWith(cfg.BootstrapEndpoints()), nil
	}
	if err = cfg.RequireManagedProxy(s.profile); err != nil {
		// The source being imported is how a node gets selected, so the
		// generic "add a source" advice does not apply to this download (#1656).
		if errors.Is(err, managedproxy.ErrNoNodeSelected) {
			return nil, errSubscriptionNeedsHostDownload
		}
		return nil, err
	}
	e, err := cage.NewEgress(cfg)
	if err != nil {
		return nil, err
	}
	return &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: e.DialContext}, Timeout: 30 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 3 || r.URL.Scheme != "https" || r.URL.User != nil {
			return errors.New("订阅重定向被拒绝")
		}
		return nil
	}}, nil
}
func (s *Server) changeProxy(action string, in proxyInput, resumeVersion *uint64) (result error) {
	// A later manual mutation supersedes any outstanding confirmation.
	// Automatic refreshes compare the source timestamp and applied revision below.
	if resumeVersion != nil && in.ConfirmRefresh == "" {
		s.pendingProxyRefresh = nil
	}
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return err
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		return err
	}
	ctx := s.operationContext()
	var localHandle string
	if action == "import-local" {
		localHandle = in.ID
		// Resolve the content-bound handle again inside the serialized job.
		// Never accept a path, subscription URL, or raw node secrets from the UI.
		confirm := in.ConfirmRefresh
		in, err = s.localProxyConfig(in.ID)
		if err != nil {
			return err
		}
		if confirm != "" {
			// Re-importing a saved local source that dropped a hop of the applied
			// route is confirmed like a source refresh: the reviewed content of
			// that job replaces the source and the route is cleared (#1574).
			action, in = "refresh", proxyInput{ID: in.ID, ConfirmRefresh: confirm}
		}
	}
	if action == "stop" {
		if err = s.closeProxyGate("内置代理已停止，外网保持关闭"); err != nil {
			return err
		}
		return managedproxy.Stop(s.profile)
	}
	if action == "select" || action == "restart" || action == "route" {
		if action == "route" {
			if len(in.Hops) > 0 {
				if err := p.SetRouteHops(in.Hops); err != nil {
					return err
				}
			} else {
				if len(in.NodeIDs) == 0 {
					return errors.New("请至少选择一个最终出口")
				}
				p.Chain = append([]string(nil), in.NodeIDs...)
				p.Selected = p.Chain[len(p.Chain)-1]
				p.RouteHops = nil
				// A one-node route is the interface's single-exit mode. It keeps
				// the exit's imported dialer-proxy hops, as select does, instead of
				// overriding them with a direct connection (#345).
				if len(p.Chain) == 1 {
					p.Chain = nil
				}
				if _, err := p.Route(); err != nil {
					return err
				}
			}
		}
		if action == "select" {
			if _, ok := p.Find(in.NodeID); !ok {
				return errors.New("所选节点已不存在，请刷新列表")
			}
			// select 表示单节点出口：替换（而非改写）现有链，避免把所选节点
			// 追加到已含该节点的链里造成重复；需要多跳请使用 route。
			p.Selected = in.NodeID
			p.Chain = nil
			p.RouteHops = nil
		}
		if in.Port != 0 {
			if in.Port < 1024 || in.Port > 65535 {
				return errors.New("代理端口应为 1024–65535")
			}
			p.Port = in.Port
			p.AutoPort = false
		}
		return s.applyProxy(p, cfg, resumeVersion, action != "restart")
	}
	_, oldRouteErr := p.Route()
	migrating := errors.Is(oldRouteErr, managedproxy.ErrLocalProxyNode)
	index := -1
	for i, src := range p.Sources {
		if src.ID == in.ID {
			index = i
			break
		}
	}
	prunedRelayNodes := 0
	if action == "delete" {
		if index < 0 {
			return errors.New("订阅来源不存在")
		}
		if p.UsesSource(p.Sources[index].ID) {
			if p.HasRelayGroups() {
				return errors.New("该来源正用于当前代理链或自动切换中转组，请先选择并应用其他路由")
			}
			return errors.New("该来源包含当前代理链中的节点，请先选择并应用其他来源的节点")
		}
		p.Sources = append(p.Sources[:index], p.Sources[index+1:]...)
		if _, ok := p.Find(p.Selected); !ok {
			p.Selected = ""
			p.Chain = nil
			p.RouteHops = nil
		}
	} else if action == "edit-node" {
		if err := checkProxyInput(action, in); err != nil {
			return err
		}
		if index < 0 {
			return errors.New("订阅来源不存在")
		}
		src := &p.Sources[index]
		if src.URL != "" && in.Server != "" {
			return errors.New("订阅节点会在更新订阅时被覆盖，请在服务商处修改；只能编辑本地导入的节点")
		}
		var node *managedproxy.Node
		for i := range src.Nodes {
			if src.Nodes[i].ID == in.NodeID {
				node = &src.Nodes[i]
				break
			}
		}
		if node == nil {
			return errors.New("节点不存在")
		}
		if in.RealityMLKEM != "" {
			if !node.SupportsRealityMLKEM() {
				return errors.New("仅支持为 VLESS REALITY 节点设置密钥交换方式")
			}
			node.RealityMLKEM = nil
			if in.RealityMLKEM != "source" {
				enabled := in.RealityMLKEM == "on"
				node.RealityMLKEM = &enabled
			}
		}
		if in.Server != "" {
			if err := node.SetAddress(in.Server, in.ServerPort); err != nil {
				return err
			}
		}
		candidate := p
		if candidate.Selected == "" {
			candidate = p.ForNodeValidation(in.NodeID)
		}
		if err = validateProxyCore(ctx, s.profile, candidate); err != nil {
			return err
		}
	} else if action == "edit" {
		if index < 0 {
			return errors.New("订阅来源不存在")
		}
		if strings.TrimSpace(in.Name) == "" || len(in.Name) > 100 || in.Interval < 0 || in.Interval > 168 {
			return errors.New("名称或更新间隔无效")
		}
		p.Sources[index].Name = strings.TrimSpace(in.Name)
		p.Sources[index].Interval = in.Interval
		if in.URL != "" {
			u, e := url.Parse(in.URL)
			if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
				return errors.New("订阅需要完整的 HTTPS 网址")
			}
			p.Sources[index].URL = in.URL
		}
		return p.Save(s.profile)
	} else {
		var data []byte
		usage := ""
		if action == "refresh" {
			if index < 0 {
				return errors.New("订阅来源不存在")
			}
			src := p.Sources[index]
			if in.ConfirmRefresh != "" {
				pending := s.pendingProxyRefresh
				if pending == nil || pending.localHandle != localHandle || pending.jobID != in.ConfirmRefresh || pending.sourceID != src.ID ||
					pending.sourceURL != src.URL || !pending.updated.Equal(src.Updated) || pending.revision != p.Revision {
					return errors.New("这次更新的确认已过期，请重新更新来源")
				}
				data, usage = pending.data, pending.usage
				defer func() {
					if result == nil {
						s.pendingProxyRefresh = nil
					}
				}()
			} else if src.URL == "" {
				// A local source is updated from new YAML in place. The source ID
				// and node names keep node IDs, selection and exit bindings (#507).
				if strings.TrimSpace(in.Content) == "" {
					return errors.New("本地来源需要提供新的配置内容才能更新")
				}
				data = []byte(in.Content)
			} else if in.Content != "" {
				return errors.New("订阅来源从订阅链接更新，不能用粘贴的内容替换")
			}
			in.Name, in.URL, in.Interval = src.Name, src.URL, src.Interval
		} else {
			data = []byte(in.Content)
			if action != "import-local" {
				in.ID = ""
			}
		}
		if in.URL != "" && action != "import-local" && in.ConfirmRefresh == "" {
			s.setMessage("正在下载节点订阅…")
			client, e := s.subscriptionClient(in.HostDownload)
			if e != nil {
				s.proxySourceFailure(in.ID, e)
				return e
			}
			defer client.CloseIdleConnections()
			data, usage, err = fetchProxySource(ctx, client, in.URL)
			if err != nil {
				if index >= 0 {
					p.Sources[index].Error = err.Error()
					p.Sources[index].Attempted = time.Now()
					_ = p.Save(s.profile)
				}
				return err
			}
		}
		importSource := p.ImportWithPruned
		if action == "refresh" && in.ConfirmRefresh != "" {
			// The subscription is already downloaded through the current route;
			// the network closes below only after the new nodes validate.
			importSource = p.ImportDroppingRoute
		}
		if prunedRelayNodes, err = importSource(in.Name, in.URL, data, in.ID, in.Interval, usage); err != nil {
			var removed *managedproxy.RouteRemovedError
			if (action == "refresh" || action == "import-local") && index >= 0 && resumeVersion != nil && errors.As(err, &removed) {
				src := p.Sources[index]
				s.pendingProxyRefresh = &pendingProxyRefresh{
					localHandle: localHandle, jobID: s.jobs.execution().id, sourceID: src.ID, sourceURL: src.URL,
					updated: src.Updated, revision: p.Revision, data: data, usage: usage,
				}
			}
			s.proxySourceFailure(in.ID, err)
			return err
		}
		added := p.Sources[len(p.Sources)-1]
		if index >= 0 && in.ID != "" {
			added = p.Sources[index]
		}
		if resumeVersion != nil {
			s.jobs.execution().proxyImport = &ProxyImportResult{SourceID: added.ID, Imported: len(added.Nodes), Skipped: len(added.Skipped)}
		}
		candidate := p
		if _, ok := candidate.Find(candidate.Selected); !ok || migrating {
			// Validate new nodes without switching the saved environment chain.
			candidate = p.ForNodeValidation(added.Nodes[0].ID)
		}
		if err = validateProxyCore(ctx, s.profile, candidate); err != nil {
			s.proxySourceFailure(in.ID, err)
			return err
		}
		if _, ok := p.Find(p.Selected); !ok {
			p.Selected = ""
		}
	}
	if migrating {
		// Even a refreshed node with the same ID must be explicitly applied.
		p.Revision = ""
		if err = p.Save(s.profile); err != nil {
			return err
		}
		s.reconcileAccountProxyFromDisk()
		return nil
	}
	if cfg.ProxyRevision != "" && cfg.ProxyRevision == p.Revision && cfg.ProxyURL == p.Endpoint() {
		if p.Selected == "" {
			if err = s.closeProxyGate("当前节点已被移除，请选择新节点"); err != nil {
				return err
			}
			if err = managedproxy.Stop(s.profile); err != nil {
				return err
			}
			if err = p.Save(s.profile); err != nil {
				return err
			}
			s.reconcileAccountProxyFromDisk()
			return nil
		}
		if err = s.applyProxy(p, cfg, resumeVersion, false); err != nil {
			return err
		}
		if prunedRelayNodes > 0 {
			s.setMessage(fmt.Sprintf("已更新订阅，并从中转组自动移除 %d 个已下线候选节点", prunedRelayNodes))
		}
		return nil
	}
	if err = p.Save(s.profile); err != nil {
		return err
	}
	s.reconcileAccountProxyFromDisk()
	if prunedRelayNodes > 0 {
		s.setMessage(fmt.Sprintf("已更新订阅，并从中转组自动移除 %d 个已下线候选节点", prunedRelayNodes))
	}
	return nil
}

func (s *Server) proxySourceFailure(id string, failure error) {
	if id == "" {
		return
	}
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return
	}
	for i := range p.Sources {
		if p.Sources[i].ID == id {
			p.Sources[i].Error = failure.Error()
			p.Sources[i].Attempted = time.Now()
			_ = p.Save(s.profile)
			return
		}
	}
}
func (s *Server) closeProxyGate(reason string) error {
	s.closeAccountProxyActive()
	if !s.vmRunning() {
		return nil
	}
	return s.revokeNetworkNow(reason, false)
}

func (s *Server) activateProxy(p managedproxy.Store, old cage.Config) (returned error) {
	// The explicit start operation already requested networking. A pause made
	// after that request must survive any core recovery within the start.
	return s.applyProxy(p, old, nil, false)
}

func (s *Server) applyProxy(p managedproxy.Store, old cage.Config, resumeVersion *uint64, selectExit bool) (returned error) {
	ctx := s.operationContext()
	previous, err := managedproxy.Load(s.profile)
	if err != nil {
		return err
	}
	vmRunning := s.vmRunning()
	firstAutoPort := p.AutoPort && p.Revision == ""
	s.setMessage("正在验证节点配置…")
	// The core resolves with the same endpoints as guest DNS and the DNS check.
	p.GuestDNS, p.BootstrapDNS = old.DNSEndpoints(), old.BootstrapEndpoints()
	if err := validateProxyCore(ctx, s.profile, p); err != nil {
		return err
	}
	// Changing the endpoint requires an environment restart; node-only switches
	// keep its SSH sessions and VM alive and revoke the gate synchronously.
	restartVM := vmRunning && (firstAutoPort || old.ProxyURL != p.Endpoint())
	if err := s.closeProxyGate("代理节点切换中，旧连接及检测授权已关闭"); err != nil {
		return err
	}
	if restartVM {
		if err := s.stopEnvironment(); err != nil {
			return err
		}
	}
	s.setMessage("正在应用内置代理节点…")
	if err := stopProxyCore(s.profile); err != nil {
		return err
	}
	// Only test the preferred port after this profile has released its own
	// listeners. Its old route may differ from the one being applied.
	var releasePort func()
	if p.AutoPort && (firstAutoPort || !vmRunning) {
		preferred := p.Port
		if firstAutoPort {
			preferred = 0
		}
		p.Port, releasePort, err = managedproxy.ReserveMixedPort(preferred)
		if err != nil {
			return fmt.Errorf("无法为内置代理分配独立端口：%w", err)
		}
		defer releasePort()
	}
	committed := false
	defer func() {
		if returned != nil && !committed {
			_ = previous.Save(s.profile)
			_ = writePrivate(s.configPath, old)
		} else if returned != nil && !errors.Is(returned, context.Canceled) {
			returned = fmt.Errorf("代理节点已保存，外网尚未恢复；请重新检查联网条件：%w", usererror.Display("恢复联网", returned, "请重新检测；仍失败时导出诊断包。"))
		}
	}()
	p.Revision = managedproxy.Token()
	cfg := old
	cfg.ExitPolicy = selectProxyExitPolicy(&p, previous, old.ExitPolicy, selectExit)
	if err := p.Save(s.profile); err != nil {
		return err
	}
	cfg.ProxyURL = p.Endpoint()
	cfg.ProxyRevision = p.Revision
	if err := writePrivate(s.configPath, cfg); err != nil {
		return err
	}
	if releasePort != nil {
		releasePort()
	}
	if err := startProxyCore(ctx, s.profile, p); err != nil {
		s.jobs.execution().stoppedProxyRevision = previous.Revision
		return err
	}
	committed = true
	s.reconcileAccountProxyFromDisk()
	s.jobs.execution().settingsSaved()
	if resumeVersion != nil {
		if err := s.resumeNetworkIntentAt(*resumeVersion); err != nil {
			return err
		}
	}
	s.mu.Lock()
	// Only a user request may resume networking, and a later pause wins even
	// when it arrived while subscription download or core startup was pending.
	paused := s.networkPaused
	s.clearProxyOutageLocked()
	s.exitProbeError = ""
	s.locationError = ""
	s.location = nil
	s.safety.Report = nil
	s.mu.Unlock()
	if s.vmRunning() {
		client, err := s.gateClient()
		if err != nil {
			return err
		}
		state, err := client.SyncProxyRevision(ctx)
		if err != nil {
			return err
		}
		s.publishGate(state)
		if paused {
			return nil
		}
		s.setMessage("节点已应用，正在重新检查环境出口…")
		return s.runSafetyCheck()
	}
	if restartVM {
		return s.startEnvironment(false)
	}
	if resumeVersion != nil {
		s.jobs.execution().proxyCheckPending = true
	}
	return nil
}

// Delay targets. A single target can time out through a working node (for
// example when the exit's route to one CDN is degraded), so a timeout on the
// primary target is retried once on the fallback before blaming the node.
const (
	proxyDelayPrimaryURL  = "https://www.gstatic.com/generate_204"
	proxyDelayFallbackURL = "https://cp.cloudflare.com/generate_204"
)

// measureProxyDelay times one node and returns the target that answered.
// Only a timeout falls back: an unloaded node or an upstream connection error
// would fail the same way on any target. Tests replace it.
var measureProxyDelay = func(ctx context.Context, profile, nodeID string) (int, string, error) {
	delay, err := managedproxy.ProbeDelay(ctx, profile, nodeID, proxyDelayPrimaryURL)
	if err == nil {
		return delay, proxyDelayPrimaryURL, nil
	}
	if !managedproxy.DelayTimedOut(err) || ctx.Err() != nil {
		return 0, "", managedproxy.DelayError(err)
	}
	delay, fallbackErr := managedproxy.ProbeDelay(ctx, profile, nodeID, proxyDelayFallbackURL)
	if fallbackErr == nil {
		return delay, proxyDelayFallbackURL, nil
	}
	if managedproxy.DelayTimedOut(fallbackErr) {
		// Both targets timed out: report the timeout, not the fallback's state.
		return 0, "", managedproxy.DelayError(err)
	}
	return 0, "", managedproxy.DelayError(fallbackErr)
}

// delayTarget names the measured target in replies only when it differs from
// the primary, so the usual reply shape stays unchanged.
func delayTarget(target string) string {
	if target == proxyDelayPrimaryURL {
		return ""
	}
	return target
}

const (
	// Batch measurement shares the core with live traffic. A small pool keeps
	// upstream connection bursts bounded; the cap bounds one request's duration.
	proxyDelayWorkers = 4
	proxyDelayMaxIDs  = 300
)

type proxyDelayResult struct {
	NodeID string `json:"node_id"`
	Delay  int    `json:"delay,omitempty"`
	Target string `json:"target,omitempty"`
	Error  string `json:"error,omitempty"`
}

type proxyDelayReply struct {
	Delay  int    `json:"delay"`
	Target string `json:"target,omitempty"`
}

// proxyDelay measures one node (node_id, reply {"delay", "target"}) or several
// (node_ids, reply {"results", "best"}). It never changes the selected node:
// "best" is the fastest successful node, which the caller may apply with
// proxy.select, so the usual exit and network checks still run.
func (s *Server) proxyDelay(w http.ResponseWriter, r *http.Request) {
	var in proxyInput
	if !readJSON(w, r, &in) {
		return
	}
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		requestError(w, err)
		return
	}
	if len(in.NodeIDs) == 0 {
		if _, ok := p.Find(in.NodeID); !ok {
			requestError(w, errors.New("节点不存在"))
			return
		}
		if reason := p.BlockedNodes()[in.NodeID]; reason != "" {
			requestError(w, errors.New(reason))
			return
		}
		if err := s.ensureProxyInterfaceBeforeUse(r.Context()); err != nil {
			requestError(w, err)
			return
		}
		delay, target, err := measureProxyDelay(r.Context(), s.profile, in.NodeID)
		if err != nil {
			var failure *managedproxy.DelayFailure
			if errors.As(err, &failure) {
				w.Header().Set("X-Cage-Proxy-Delay", failure.Code)
			}
			requestError(w, err)
			return
		}
		jsonReply(w, proxyDelayReply{Delay: delay, Target: delayTarget(target)})
		return
	}
	if in.NodeID != "" {
		requestError(w, errors.New("node_id 与 node_ids 只能填写一个"))
		return
	}
	if len(in.NodeIDs) > proxyDelayMaxIDs {
		requestError(w, fmt.Errorf("一次最多测速 %d 个节点", proxyDelayMaxIDs))
		return
	}
	seen := map[string]bool{}
	for _, id := range in.NodeIDs {
		if _, ok := p.Find(id); !ok {
			requestError(w, errors.New("节点不存在"))
			return
		}
		if seen[id] {
			requestError(w, errors.New("测速列表包含重复节点"))
			return
		}
		seen[id] = true
	}
	if err := s.ensureProxyInterfaceBeforeUse(r.Context()); err != nil {
		requestError(w, err)
		return
	}
	blocked := p.BlockedNodes()
	results := make([]proxyDelayResult, len(in.NodeIDs))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(proxyDelayWorkers, len(in.NodeIDs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				id := in.NodeIDs[i]
				if reason := blocked[id]; reason != "" {
					results[i] = proxyDelayResult{NodeID: id, Error: reason}
					continue
				}
				delay, target, err := measureProxyDelay(r.Context(), s.profile, id)
				results[i] = proxyDelayResult{NodeID: id, Delay: delay, Target: delayTarget(target)}
				if err != nil {
					results[i] = proxyDelayResult{NodeID: id, Error: err.Error()}
				}
			}
		}()
	}
	for i := range in.NodeIDs {
		if r.Context().Err() != nil {
			break
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if err := r.Context().Err(); err != nil {
		requestError(w, errors.New("测速已取消"))
		return
	}
	best := ""
	bestDelay := 0
	for _, result := range results {
		if result.Error == "" && result.Delay > 0 && (best == "" || result.Delay < bestDelay) {
			best, bestDelay = result.NodeID, result.Delay
		}
	}
	jsonReply(w, map[string]any{"results": results, "best": best})
}
func (s *Server) proxyConnections(w http.ResponseWriter, r *http.Request) {
	var response struct {
		Upload      int64 `json:"uploadTotal"`
		Download    int64 `json:"downloadTotal"`
		Connections []struct {
			ID       string `json:"id"`
			Upload   int64  `json:"upload"`
			Download int64  `json:"download"`
			Metadata struct {
				Network string `json:"network"`
				Host    string `json:"host"`
				IP      string `json:"destinationIP"`
				Port    string `json:"destinationPort"`
			} `json:"metadata"`
		} `json:"connections"`
	}
	if err := managedproxy.API(r.Context(), s.profile, "GET", "/connections", nil, &response); err != nil {
		jsonReply(w, map[string]any{"connections": []any{}, "uploadTotal": 0, "downloadTotal": 0})
		return
	}
	items := []any{}
	for i, c := range response.Connections {
		if i >= 100 {
			break
		}
		host := c.Metadata.Host
		if host == "" {
			host = c.Metadata.IP
		}
		items = append(items, map[string]any{"id": c.ID, "host": host, "port": c.Metadata.Port, "network": c.Metadata.Network, "upload": c.Upload, "download": c.Download})
	}
	jsonReply(w, map[string]any{"connections": items, "uploadTotal": response.Upload, "downloadTotal": response.Download})
}
func (s *Server) proxyLogs(w http.ResponseWriter, r *http.Request) {
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		requestError(w, err)
		return
	}
	// Whitelisted lifecycle messages avoid publishing upstream raw log lines,
	// which can contain subscription secrets, credentials and host paths.
	lines := []string{"客机公网 UDP、IPv6、ICMP：阻断", "业务 DNS：经选定节点转发", "代理基础设施 DNS：" + strings.Join(p.NodeResolvers(), "、") + "（主机网络，并行查询）"}
	if proxyInterfaceCoreRunning(r.Context(), s.profile, p) {
		lines = append(lines, "内置核心运行中；已读回当前节点选择")
		if p.HasRelayGroups() {
			lines = append(lines, "中转自动切换：已启用（最终出口保持固定）")
		}
		if cfg, cfgErr := loadConfig(s.configPath); cfgErr == nil && s.proxyStore.Applied(s.profile, cfg.ProxyURL, cfg.ProxyRevision) == nil {
			if bindErr := s.checkProxyInterfaceBinding(r.Context()); bindErr != nil && !os.IsNotExist(bindErr) {
				lines = append(lines, bindErr.Error())
			}
		}
	} else {
		lines = append(lines, "内置核心未就绪；不会直连回退")
		if _, err := proxyCorePath(); err != nil {
			lines = append(lines, err.Error())
		}
	}
	for _, src := range p.Sources {
		lines = append(lines, src.Updated.Format("2006-01-02 15:04")+" · "+src.Name+" · "+src.Error)
	}
	s.mu.Lock()
	if issue := s.currentNetworkErrorLocked(); issue != "" {
		lines = append(lines, issue)
	}
	s.mu.Unlock()
	jsonReply(w, map[string]any{"lines": lines})
}
func (s *Server) refreshProxySubscriptions() {
	if s.busy() {
		return
	}
	p, err := s.proxyStore.Load(s.profile)
	if err != nil {
		return
	}
	for _, src := range p.Sources {
		if src.URL != "" && src.Interval > 0 && time.Since(src.Updated) >= time.Duration(src.Interval)*time.Hour && time.Since(src.Attempted) > 15*time.Minute {
			// Startup can reach a due source before the applied core is up.
			// No download was attempted, so leave the source due for the next
			// round instead of recording a failure and waiting 15 minutes.
			cfg, err := loadConfig(s.configPath)
			if err != nil || s.proxyStore.Applied(s.profile, cfg.ProxyURL, cfg.ProxyRevision) != nil {
				return
			}
			ctx, cancel := context.WithTimeout(s.lifetimeContext(), 2*time.Second)
			defer cancel()
			if !managedproxy.Running(ctx, s.profile, p) {
				return
			}
			// Automatic refresh never opts into a host-network fallback.
			_, _ = s.submitJob("proxy-update", func() error { return s.changeProxy("refresh", proxyInput{ID: src.ID}, nil) })
			return
		}
	}
}

// Before serving requests, retire an older core that could still expose local
// nodes through the environment group or through per-account credentials.
func (s *Server) retireLocalProxyCore() error {
	path := filepath.Join(managedproxy.Dir(s.profile), "config.yaml")
	file, statErr := os.Stat(path)
	if statErr != nil {
		return nil
	}
	_, err := managedproxy.BoundInterface(path)
	if !errors.Is(err, managedproxy.ErrLocalProxyNode) {
		return nil
	}
	_ = s.closeProxyGate(err.Error())
	// CLI operations can replace the generated file while the gate is closing.
	current, err := os.Stat(path)
	if err != nil || !os.SameFile(file, current) {
		return nil
	}
	if err := managedproxy.Stop(s.profile); err != nil {
		return err
	}
	// The source records used for migration remain in sources.json. Without
	// the retired runtime the next core start must render the filtered store.
	if current, err := os.Stat(path); err == nil && os.SameFile(file, current) {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	s.mu.Lock()
	s.proxyNetworkLost = true
	s.proxyInterfaceLost, s.proxyInterfaceError = false, ""
	s.mu.Unlock()
	return nil
}

const proxyNotReadyReason = "内置代理未就绪；外网保持关闭"

func (s *Server) checkProxyHealth() {
	s.checkProxyHealthWith(managedproxy.RunningStage)
}

func (s *Server) checkProxyHealthWith(runningStage func(context.Context, string, managedproxy.Store) string) {
	if s.busy() {
		return
	}
	cfg, err := loadConfig(s.configPath)
	if !s.vmRunning() {
		return
	}
	if err != nil {
		_ = s.closeProxyGate("代理配置无法读取，外网保持关闭")
		return
	}
	// Every five seconds: reuse the parse while the store bytes are unchanged.
	p, err := s.proxyStore.Load(s.profile)
	ctx, cancel := context.WithTimeout(s.lifetimeContext(), 2*time.Second)
	defer cancel()
	reason := proxyNotReadyReason
	stage := ""
	if err != nil {
		stage = "store.load"
	} else if _, routeErr := p.Route(); errors.Is(routeErr, managedproxy.ErrLocalProxyNode) {
		reason = routeErr.Error()
		stage = "route.local_node"
	} else if s.proxyStore.Applied(s.profile, cfg.ProxyURL, cfg.ProxyRevision) != nil {
		stage = "store.unapplied"
	} else {
		stage = runningStage(ctx, s.profile, p)
		coreReady := stage == ""
		if s.observeCoreForRecovery(ctx, cfg.Fingerprint(), coreReady) || coreReady {
			return
		}
	}
	s.mu.Lock()
	previouslyOpen := s.safety.Gate != nil && s.safety.Gate.Mode == cage.GateOpen
	previousError := s.safety.monitorError
	s.mu.Unlock()
	_ = s.closeProxyGate(reason)
	s.mu.Lock()
	s.safety.monitorError = reason
	if s.recovery.RunID != "" {
		s.recovery = networkRecovery{}
	}
	s.mu.Unlock()
	if previouslyOpen || previousError != reason {
		diagnostics.Log("warn", "proxy", "proxy health check failed; egress gate closed (stage="+stage+")")
	}
}

// observeCoreForRecovery returns true if the live gate is already closed.
// An unhealthy core must not revoke an already closed gate again: that would
// replace its epoch and discard the outstanding recovery or policy failure.
func (s *Server) observeCoreForRecovery(ctx context.Context, configuration string, coreReady bool) bool {
	s.mu.Lock()
	gate := s.safety.Gate
	existing := s.recovery
	pauseVersion := s.safety.pauseVersion
	s.mu.Unlock()
	if gate == nil || gate.Mode != cage.GateClosed || gate.Configuration != configuration {
		return false
	}
	if coreReady && !existing.coreUnavailable && (gate.Reason != proxyNotReadyReason ||
		recoveryMatches(existing, *gate, configuration, false, pauseVersion)) {
		return false // A steady healthy tick cannot advance the queue.
	}
	client, err := s.gateClient()
	if err != nil {
		return false
	}
	state, err := client.Status(ctx)
	if err != nil {
		return false
	}
	s.publishGate(state)
	if state.Mode != cage.GateClosed || state.Configuration != configuration {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.networkPaused || s.closing || !s.ready || state.Report == nil ||
		s.safety.pauseVersion != pauseVersion || s.recovery != existing ||
		s.safety.Gate == nil || s.safety.Gate.RunID != state.RunID || s.safety.Gate.Epoch != state.Epoch {
		return true
	}
	if recoveryMatches(existing, state, configuration, false, pauseVersion) {
		s.recovery.coreUnavailable = !coreReady
		now := time.Now()
		if coreReady && existing.coreUnavailable && !existing.coreRecoveryAdvanced &&
			existing.Attempts > 0 && existing.Next.After(now.Add(15*time.Second)) {
			s.recovery.coreRecoveryAdvanced = true
			s.recovery.Next = now
			diagnostics.Log("info", "network", "proxy core ready; pending full recheck advanced")
		}
		return true
	}
	if coreReady && state.Reason == proxyNotReadyReason {
		s.recovery = networkRecovery{
			RunID: state.RunID, Configuration: state.Configuration, Epoch: state.Epoch,
			PauseVersion: pauseVersion, Next: time.Now().Add(15 * time.Second),
		}
		diagnostics.Log("warn", "network", "temporary monitoring failure; full recheck scheduled: "+state.Reason)
	}
	return true
}
