import { execFileSync } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

// Run the actual callbacks with controllable UI queues. No devices, accounts or network.
const here = dirname(fileURLToPath(import.meta.url));
const android = join(here, "src/io/github/leexeo/cage/mobile");
const zxing = process.env.ZXING_CORE || join(here, "../.build/android/zxing-core-3.5.3.jar");
function part(source, from, to) {
  const start = source.indexOf(from), end = source.indexOf(to, start);
  if (start < 0 || end < 0) throw new Error(`Missing fixture boundary: ${from} … ${to}`);
  return source.slice(start, end);
}
function run(t, source, { swift = false, jar = "" } = {}) {
  const cwd = mkdtempSync(join(tmpdir(), "mobile-foreground-"));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const file = swift ? "probe.swift" : "Probe.java";
  writeFileSync(join(cwd, file), source);
  const exec = (cmd, ...args) => execFileSync(cmd, args, { cwd, timeout: 30000, stdio: "pipe" });
  if (swift) {
    exec("swiftc", "-swift-version", "5", file, "-o", "probe");
    exec(join(cwd, "probe"));
  } else {
    const cp = jar ? cwd + delimiter + jar : cwd;
    exec("javac", "--release", "8", "-encoding", "UTF-8", "-cp", cp, file);
    exec("java", "-ea", "-cp", cp, "Probe");
  }
}

test("Android restores only the foreground computer and discards superseded connections", t => {
  const src = readFileSync(join(android, "MainActivity.java"), "utf8");
  run(t, String.raw`
import java.util.*;
import java.time.Instant;
import java.io.IOException;
class Base { protected void onStart(){} }
class android { static class view { static class ViewGroup { void removeView(Object v){} } } }
class Probe extends Base {
    static class View {
        void evaluateJavascript(String js,Object arg){} void stopLoading(){} void destroy(){} void remove(){}
        Object getParent(){return null;} void setText(Object s){} String getText(){return "";}
    }
    static class Uri {
        static Uri parse(String s){return new Uri();}
        String getScheme(){return "http";} String getHost(){return "127.0.0.1";}
        int getPort(){return 1234;} String getUserInfo(){return null;}
    }
    static class Client {
        boolean ok, closed;
        boolean resume(){return ok;} void suspend(){} void close(){assert !closed; closed=true;}
        void reportDevice(String os,String model){} String startUI(String root){return "";}
    }
    static class Cagemobile {
        static Client restored;
        static Client openSaved(String relay,String lookup,String pin,Object device){
            assert relay.equals("relay") && pin.equals("A") && lookup.equals("lookup-A") : "wrong computer: "+pin;
            assert restored==null; return restored=new Client();
        }
        static Client open(Object... args){throw new AssertionError();}
    }
    static class Invitation { String room,token; Instant expiry; static String pin(String s){return s;} }
    static class Credentials {
        boolean savedA=true;
        boolean saved(){return true;}
        boolean saved(String relay,String pin){return savedA || pin.equals("B");}
        String lookup(String relay,String pin){return "lookup-"+pin;}
        boolean matches(String relay,String pin){return pin.equals("B");}
        String getString(String key,String fallback){return key.equals("pin")?"B":"relay";}
    }
    static class R { static class string {
        static int some_connections_expired,save_fingerprint_in_settings,verify_and_save_host,device_key_loading,
            invitation_required,invitation_expired,invitation_used,verifying_computer,computer_numbered,
            reconnect,connect_workspace,reconnect_failed,invitation_connect_failed;
    } }
    String getString(int key,Object... args){return "";}
    String preferredRelay(){return "";} String selectedRelay(){return "";}
    String extractUI(){return "";} String deviceModel(){return "";}
    Object device=new Object(),imported;
    Invitation invitation;
    View status=new View(),pinField=status,connect=status,inviteStatus=status;
    Credentials credentials=new Credentials(),trust=credentials;
    java.util.concurrent.Executor worker=Runnable::run;
    Queue<Runnable> ui=new ArrayDeque<>();
    boolean busy,didBackground=true;
    int generation,lifecycleGeneration,workspaceRevision;
    boolean isDestroyed(){return false;} void runOnUiThread(Runnable f){ui.add(f);}
    void setConnecting(boolean value){busy=value;}
    void showSetup(){workspaceRevision++; viewingWorkspace=false;}
    void enterDevice(ConnectedDevice d){workspaceRevision++; activeDevice=d; viewingWorkspace=true;}
    void showPair(boolean b){} void broadcastDevices(){} void createBrowser(ConnectedDevice d){}
    ${part(src,"private WebView browser;", "private FrameLayout root;")}
    static class WebView extends View {}
    static class ScriptHandler extends View {}
    ${part(src,"private void connect()", "private void setConnecting(")}
    ${part(src,"private static void close(Client", "private void endSession()")}
    ${part(src,"@Override protected void onStart()", "@Override protected void onPause()")}
    ConnectedDevice add(String pin,boolean ok) {
        ConnectedDevice d=new ConnectedDevice("relay",pin,new Client(),null,pin);
        d.client.ok=ok; d.view=new WebView(); connections.put(d.hostKey,d); return d;
    }
    public static void main(String[] args) {
        for(String mode:new String[]{"both","active","switch","leave","lateSwitch","lateLeave","inactive","replaced","switchBoth","home","forgotten"}){
            Cagemobile.restored=null;
            Probe p=new Probe();
            ConnectedDevice b=p.add("B",!mode.equals("both")&&!mode.equals("inactive")&&!mode.equals("switchBoth"));
            ConnectedDevice a=p.add("A",mode.equals("inactive"));
            p.enterDevice(a);
            if(mode.equals("home")) p.showSetup();
            if(mode.equals("forgotten")) p.credentials.savedA=false;
            p.onStart();
            if(mode.equals("switch")||mode.equals("switchBoth")) p.enterDevice(b);
            if(mode.equals("leave")) p.showSetup();
            if(mode.equals("replaced")) p.add("A",true);
            p.ui.remove().run();
            if(mode.equals("lateSwitch")) p.enterDevice(b);
            if(mode.equals("lateLeave")) p.showSetup();
            while(!p.ui.isEmpty()) p.ui.remove().run();
            boolean restore=mode.equals("both")||mode.equals("active");
            assert (Cagemobile.restored!=null)==(restore||mode.startsWith("late")) : mode;
            if(Cagemobile.restored!=null) assert Cagemobile.restored.closed==!restore : mode;
            assert !p.busy && b.client.closed==!b.client.ok : mode;
            assert a.client.closed==(!a.client.ok&&!mode.equals("replaced")) : mode;
            if(restore) assert p.activeDevice.client==Cagemobile.restored : mode;
        }
    }
}`);
});

test("iOS does not restore a promoted device or override navigation", { skip: process.platform !== "darwin" }, t => {
  const src = readFileSync(join(here, "../ios/CageMobile/CageMobile.swift"), "utf8");
  run(t, String.raw`
import Foundation
struct Host:Equatable { let pin:String; let relay="relay" }
enum InputError:Error { case unavailable }
struct Bundle {
    static let main=Bundle()
    let path=""
    func url(forResource:String,withExtension:String?)->Bundle?{self}
}
struct HostKeychain {
    let host:Host
    var lookup:String{"lookup-"+host.pin}
    static var savedA=true
    static func read(host:Host)throws->HostKeychain?{savedA || host.pin=="B" ? HostKeychain(host:host) : nil}
}
final class CMConnection {
    static var restored:CMConnection?
    static func connectSaved(relay:String,lookup:String,pin:String,assets:String)throws->CMConnection{
        precondition(pin=="A" && lookup=="lookup-A" && restored==nil)
        restored=CMConnection(true); return restored!
    }
    let ok:Bool
    var closed=false
    init(_ ok:Bool){self.ok=ok}
    func resume()->Bool{ok}
    func suspend(){}
    func close(){precondition(!closed);closed=true}
}
final class WKWebView {
    func stopLoading(){}
    var navigationDelegate:String?
    var configuration:WKWebView{self}
    var userContentController:WKWebView{self}
    func removeScriptMessageHandler(forName:String){}
    func evaluateJavaScript(_ script:String){}
}
final class WorkspaceNavigation {
    var resumed:WKWebView?
    func resume(_ view:WKWebView) { resumed=view }
}
final class DispatchQueue {
    static let main=DispatchQueue()
    static func global()->DispatchQueue{main}
    var actions:[()->Void]=[]
    func async(_ action:@escaping ()->Void){actions.append(action)}
    func flush(){while !actions.isEmpty{actions.removeFirst()()}}
}
${part(src,"struct ConnectedDevice:", "final class DeviceWebBridge")}
final class Probe {
    var didBackground=true,lifecycleGeneration=0,showingWorkspace=true,connecting=false,generation=0,workspaceRevision=0
    var status="",selectedDeviceID:String?="A",session:CMConnection?
    let linkQueue=DispatchQueue()
    var devices:[ConnectedDevice]=[]
    var selectedDevice:ConnectedDevice?{devices.first{$0.id==selectedDeviceID}}
    var navigationDelegates:[String:AnyObject]=[:]
    func publishDevices(){}
    func addDevice(_ c:CMConnection,host:Host){session=c;selectedDeviceID=host.pin;showingWorkspace=true}
    ${part(src,"func leaveWorkspace()", "func openArchivedSessions()")}
    ${part(src,"func selectDevice(", "func nameDevice(")}
    ${part(src,"func disconnectDevice(", "func disconnect()")}
    ${part(src,"private func connectSavedHost(", "func handleBackground()")}
    ${part(src,"func handleForeground()", "func startPreview()")}
}
var connectingStatus:String?
for mode in ["active","both","switch","leave","lateSwitch","lateLeave","inactive","replaced","switchBoth","home","forgotten"] {
    CMConnection.restored=nil
    let p=Probe()
    func item(_ id:String,_ ok:Bool)->ConnectedDevice{
        ConnectedDevice(id:id,name:id,host:Host(pin:id),connection:CMConnection(ok),webView:WKWebView())
    }
    let a=item("A",mode=="inactive"), b=item("B",mode != "both" && mode != "inactive" && mode != "switchBoth")
    p.devices=mode=="switchBoth" ? [b,a] : [a,b]
    let delegate=WorkspaceNavigation()
    p.navigationDelegates["B"]=delegate
    if mode=="home"{p.leaveWorkspace()}
    HostKeychain.savedA=mode != "forgotten"
    p.handleForeground(); p.linkQueue.flush()
    if mode=="switch" || mode=="switchBoth"{p.selectDevice("B")}
    if mode=="leave"{p.leaveWorkspace()}
    if mode=="replaced"{p.devices[0]=item("A",true)}
    DispatchQueue.main.flush()
    if mode=="active"{connectingStatus=p.status}
    if mode=="both"{precondition(p.status==connectingStatus,"second attempt replaced the connecting status")}
    p.linkQueue.flush()
    if mode=="lateSwitch"{p.selectDevice("B")}
    if mode=="lateLeave"{p.leaveWorkspace()}
    DispatchQueue.main.flush(); p.linkQueue.flush()
    let restore=mode=="both" || mode=="active"
    precondition((CMConnection.restored != nil)==(restore || mode.hasPrefix("late")),mode)
    if let c=CMConnection.restored{precondition(c.closed == !restore,mode)}
    precondition(!p.connecting && b.connection!.closed == !b.connection!.ok,mode)
    precondition((delegate.resumed === b.webView) == b.connection!.ok,mode)
    precondition(a.connection!.closed == (!a.connection!.ok && mode != "replaced"),mode)
    if restore{precondition(p.session === CMConnection.restored,mode)}
}`, { swift: true });
});

test("iOS restores only a failed workspace, once per successful navigation", { skip: process.platform !== "darwin" }, t => {
  const src = readFileSync(join(here, "../ios/CageMobile/CageMobile.swift"), "utf8");
  run(t, String.raw`
import Foundation
protocol WKNavigationDelegate: AnyObject {}
final class WKNavigation {}
struct WKFrameInfo { let isMainFrame: Bool }
struct WKNavigationAction { let request: URLRequest; let targetFrame: WKFrameInfo? }
enum WKNavigationActionPolicy { case cancel, allow }
struct WKNavigationResponse { let isForMainFrame: Bool; let response: URLResponse }
enum WKNavigationResponsePolicy { case cancel, allow }
final class WKWebView {
    var navigationDelegate: WKNavigationDelegate?
    var url: URL?
    var isLoading = false
    var configuration: WKWebView { self }
    var websiteDataStore: WKWebView { self }
    var httpCookieStore: WKWebView { self }
    var reply: (([HTTPCookie]) -> Void)?
    func getAllCookies(_ f: @escaping ([HTTPCookie]) -> Void) { reply = f }
    var loaded: [URL] = []
    func load(_ request: URLRequest) -> WKNavigation? {
        loaded.append(request.url!)
        return WKNavigation()
    }
    func evaluateJavaScript(_ script: String) {}
}
${part(src, "private final class WorkspaceNavigation:", "private struct Workspace:")}

do {
    let entry = URL(string: "http://127.0.0.1:43210/link-bootstrap#initial")!
    let view = WKWebView()
    let root = URL(string: "/", relativeTo: entry)!.absoluteURL
    view.url = root
    var issued = 0, failures = 0
    let nav = WorkspaceNavigation(entry, renew: {
        issued += 1
        return URL(string: "/link-bootstrap#new", relativeTo: root)!.absoluteURL
    }, unavailable: { failures += 1 })
    view.navigationDelegate = nav
    func response(_ path: String, _ status: Int, main: Bool = true) -> WKNavigationResponsePolicy {
        let url = URL(string: path, relativeTo: root)!.absoluteURL
        let http = HTTPURLResponse(url: url, statusCode: status, httpVersion: nil, headerFields: nil)!
        var result: WKNavigationResponsePolicy?
        nav.webView(view, decidePolicyFor: WKNavigationResponse(isForMainFrame: main, response: http)) { result = $0 }
        return result!
    }
    precondition(response("/", 200) == .allow)
    precondition(response("/", 401, main: false) == .allow)
    precondition(response("/api/status", 401) == .allow)
    precondition(response("http://127.0.0.1:43211/", 401) == .allow)
    precondition(issued == 0)
    nav.suspend()
    precondition(response("/?page=archived", 401) == .cancel)
    precondition(issued == 0)
    nav.resume(view)
    precondition(view.loaded.count == 1 && view.loaded[0].query == "page=archived" && view.loaded[0].fragment == "new")
    let replacement = WKNavigation()
    nav.webView(view, didStartProvisionalNavigation: replacement)
    nav.webView(view, didFailProvisionalNavigation: WKNavigation(), withError: URLError(.cancelled))
    nav.webView(view, didFinish: replacement)
    nav.suspend(); nav.resume(view)
    let oldCheck = view.reply!
    nav.suspend()
    oldCheck([])
    precondition(issued == 1 && failures == 0)
    nav.webViewWebContentProcessDidTerminate(view)
    precondition(issued == 1)
    nav.resume(view)
    precondition(issued == 2 && failures == 0)
    precondition(response("/", 401) == .cancel)
    precondition(issued == 2 && failures == 1)
}
`, { swift: true });
});

test("Android consumes only frames from the current camera", {
  skip: !existsSync(zxing) && "set ZXING_CORE or build Android to cache ZXing",
}, t => {
  const src = readFileSync(join(android, "ScanActivity.java"), "utf8");
  run(t, String.raw`
import com.google.zxing.*;
import com.google.zxing.common.*;
import com.google.zxing.qrcode.*;
import java.util.concurrent.*;
import java.util.concurrent.atomic.*;
class Camera {
    int returned;
    void setPreviewCallbackWithBuffer(Object callback){}
    void release(){}
    void addCallbackBuffer(byte[] data){returned++;}
}
class Intent {String code; Intent putExtra(String key,String v){code=v;return this;}}
class HapticFeedbackConstants {static int CONFIRM;}
class R {static class string {static int scan_cage_qr;}}
class Base {
    public void onPreviewFrame(byte[] data,Camera source){}
    void performHapticFeedback(int id){}
    void animateScan(boolean flag){}
    void setText(String value){}
}
class Probe extends Base {
    Base finder=this,message=this;
    int RESULT_OK;
    String scanned;
    boolean finished;
    Camera camera;
    String getString(int id){return "";}
    boolean isFinishing(){return false;}
    void setResult(int code,Intent data){scanned=data.code;}
    void finish(){}
    ConcurrentLinkedQueue<Runnable> ui=new ConcurrentLinkedQueue<>();
    void runOnUiThread(Runnable r){ui.add(r);}
    ${part(src,"private final QRCodeReader", "private boolean resumed")}
    ${part(src,"private void stop()", "@Override public void onResume()")}
    void start(){camera=new Camera();previewWidth=640;previewHeight=480;cameraGeneration++;}
    void flush()throws Exception{
        decoder.submit(()->{}).get(3,TimeUnit.SECONDS);
        while(!ui.isEmpty())ui.remove().run();
    }
    static byte[] frame(String code)throws Exception{
        BitMatrix qr=new QRCodeWriter().encode(code,BarcodeFormat.QR_CODE,640,480);
        byte[] data=new byte[640*480*3/2];
        for(int y=0;y<480;y++)for(int x=0;x<640;x++)data[y*640+x]=(byte)(qr.get(x,y)?0:255);
        return data;
    }
    public static void main(String[] args)throws Exception{
        Probe p=new Probe();
        try {
            p.start();
            Camera old=p.camera;
            byte[] a=frame("CAGE1:A");
            p.onPreviewFrame(a,old);
            p.decoder.submit(()->{}).get(3,TimeUnit.SECONDS);
            p.stop(); p.start(); p.flush();
            assert p.scanned==null;
            p.onPreviewFrame(frame("ordinary QR"),old); p.flush();
            assert p.camera.returned==0;
            p.onPreviewFrame(a,old); p.flush();
            assert p.scanned==null;
            p.onPreviewFrame(frame("ordinary QR"),p.camera); p.flush();
            assert p.camera.returned==1;
            p.onPreviewFrame(frame("CAGE1:B"),p.camera); p.flush();
            assert "CAGE1:B".equals(p.scanned);
        } finally {p.decoder.shutdownNow();}
    }
}`, { jar: zxing });
});
