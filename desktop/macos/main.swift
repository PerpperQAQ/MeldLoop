import AppKit
import WebKit
import CryptoKit

struct SampleSession: Decodable {
    let origin: String
    let project: String
    let certificateSHA256: String
    let assertion: String
}

final class Client: NSObject, NSApplicationDelegate, WKNavigationDelegate, URLSessionTaskDelegate {
    let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 1150, height: 790),
                          styleMask: [.titled, .closable, .miniaturizable, .resizable], backing: .buffered, defer: false)
    lazy var platform = PlatformWorkspace(window: window)
    let web = WKWebView()
    let defaults = UserDefaults.standard
    var origin: URL?
    var project = ""
    private var memberInbox = false
    private var loadedMemberEntry: Bool?
    var pinnedDigest: String?
    var lastRequest: URLSessionDataTask?

    func applicationDidFinishLaunching(_ notification: Notification) {
        let menu = NSMenu(), appItem = NSMenuItem(), editItem = NSMenuItem()
        menu.addItem(appItem)
        menu.addItem(editItem)
        let appMenu = NSMenu(), edit = NSMenu(title: "编辑")
        let settings = appMenu.addItem(withTitle: "连接团队工作台…", action: #selector(connect), keyEquivalent: ",")
        settings.target = self
        appMenu.addItem(withTitle: "退出 MeldLoop", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        appItem.submenu = appMenu
        for (label, action, key) in [("剪切","cut:","x"),("复制","copy:","c"),("粘贴","paste:","v"),("全选","selectAll:","a")] {
            edit.addItem(withTitle: label, action: Selector(action), keyEquivalent: key)
        }
        editItem.submenu = edit
        let workspaces = NSMenu(title: "工作区"), workspaceItem = NSMenuItem()
        menu.addItem(workspaceItem)
        workspaceItem.submenu = workspaces
        workspaces.addItem(withTitle:"MeldLoop 工作台",action:#selector(openPlatform),keyEquivalent:"1").target = self
        workspaces.addItem(withTitle:"成员协作",action:#selector(openMember),keyEquivalent:"2").target = self
        workspaces.addItem(withTitle:"项目协调 Agent",action:#selector(openCoordinator),keyEquivalent:"3").target = self
        if Bundle.main.object(forInfoDictionaryKey:"MeldLoopEnterpriseDemo") as? Bool == true {
            workspaces.addItem(.separator())
            workspaces.addItem(withTitle:"预约交付对话演示",action:#selector(openConversationDemo),keyEquivalent:"7").target = self
            workspaces.addItem(withTitle:"企业负责人样例",action:#selector(openDirector),keyEquivalent:"4").target = self
            workspaces.addItem(withTitle:"新成员接手样例",action:#selector(openNewcomer),keyEquivalent:"6").target = self
            workspaces.addItem(withTitle:"平台管理员样例",action:#selector(openAdmin),keyEquivalent:"5").target = self
        }
        platform.openCoordinator = { [weak self] in self?.openCoordinator() }
        NSApp.mainMenu = menu
        window.title = "MeldLoop · 团队工作台"
        window.minSize = NSSize(width: 650, height: 480)
        window.contentView = web
        window.center()
        window.setFrameAutosaveName("MeldLoopWorkspace")
        window.makeKeyAndOrderFront(nil)
        web.configuration.userContentController.addUserScript(WKUserScript(source:"document.documentElement.dataset.meldloopMemberDesktop='true'",injectionTime:.atDocumentEnd,forMainFrameOnly:true))
        web.navigationDelegate = self
        NSApp.activate(ignoringOtherApps: true)

        if let i = CommandLine.arguments.firstIndex(of: "--sample"), i+1 < CommandLine.arguments.count {
            let file = URL(fileURLWithPath: CommandLine.arguments[i+1])
            do {
                let sample = try JSONDecoder().decode(SampleSession.self, from: Data(contentsOf: file))
                guard let url = Self.server(sample.origin), url.host == "127.0.0.1",
                      sample.certificateSHA256.range(of: "^[a-f0-9]{64}$", options: .regularExpression) != nil else { throw URLError(.badURL) }
                save(server: url, project: sample.project, pin: sample.certificateSHA256)
                signIn(sample.assertion)
            } catch { showError("无法读取本机预约样例配置。") }
        } else { openPlatform() }
    }

    @objc func openPlatform() { platform.show() }

    @objc func openConversationDemo() { platform.showConversationDemo() }
    @objc func openDirector() { platform.showDemoAccount(admin:false) }
    @objc func openAdmin() { platform.showDemoAccount(admin:true) }

    @objc func openNewcomer() { _ = platform.showMemberSample(inbox:false,newcomer:true) }
    @objc func openMember() { openTeam(inbox:false) }
    @objc func openCoordinator() { platform.showProjectCoordinator() }
    private func openTeam(inbox: Bool) {
        memberInbox = inbox
        if defaults.string(forKey:"server") == nil && platform.showMemberSample(inbox:inbox) { return }
        platform.mount(web,title:inbox ? "MeldLoop · 项目协调 Agent" : "MeldLoop · 成员协作")
        if let saved = defaults.string(forKey: "server"), let url = Self.server(saved) {
            origin = url
            project = defaults.string(forKey: "project") ?? ""
            pinnedDigest = url.host == "127.0.0.1" ? defaults.string(forKey: "samplePin") : nil
            if loadedMemberEntry != memberInbox || web.url?.host != url.host || web.url?.port != url.port || web.url?.path.hasPrefix("/pm") != true { loadWorkspace() }
        } else { connect() }
    }

    func applicationWillTerminate(_ note: Notification) { platform.stop() }

    static func server(_ value: String) -> URL? {
        guard let u = URLComponents(string: value.trimmingCharacters(in: .whitespacesAndNewlines)),
              u.scheme == "https", let host = u.host, !host.isEmpty, u.user == nil, u.password == nil,
              u.path.isEmpty || u.path == "/", u.query == nil, u.fragment == nil else { return nil }
        var normalized = u
        normalized.path = ""
        return normalized.url
    }

    func save(server: URL, project: String, pin: String?) {
        origin = server
        self.project = project
        pinnedDigest = pin
        defaults.set(server.absoluteString, forKey: "server")
        defaults.set(project, forKey: "project")
        defaults.set(pin, forKey: "samplePin")
    }

    @objc func connect() {
        let alert = NSAlert()
        alert.messageText = "连接团队工作台"
        alert.informativeText = "输入团队服务的 HTTPS 地址和身份提供方签发的成员登录凭证。"
        let address = NSTextField(string: origin?.absoluteString ?? "")
        address.placeholderString = "https://团队服务地址"
        let token = NSSecureTextField()
        token.placeholderString = "成员登录凭证"
        let fields = NSStackView(views: [address,token])
        fields.orientation = .vertical
        fields.alignment = .width
        fields.frame = NSRect(x:0,y:0,width:390,height:60)
        alert.accessoryView = fields
        alert.addButton(withTitle: "连接")
        alert.addButton(withTitle: "取消")
        guard alert.runModal() == .alertFirstButtonReturn else { return }
        guard let url = Self.server(address.stringValue), !token.stringValue.isEmpty else {
            showError("请填写有效的 HTTPS 服务地址和成员登录凭证。"); return
        }
        let pin = url == origin ? pinnedDigest : nil
        save(server: url, project: url == origin ? project : "", pin: pin)
        signIn(token.stringValue)
    }

    func showError(_ message: String) {
        let alert = NSAlert()
        alert.messageText = "工作台连接未完成"
        alert.informativeText = message
        alert.addButton(withTitle: "好")
        alert.beginSheetModal(for: window)
    }

    func signIn(_ assertion: String) {
        guard let server = origin else { return }
        lastRequest?.cancel()
        var request = URLRequest(url: server.appendingPathComponent("api/pm/v1/session"))
        request.httpMethod = "POST"
        request.setValue(server.absoluteString, forHTTPHeaderField: "Origin")
        request.setValue("Bearer " + assertion, forHTTPHeaderField: "Authorization")
        let session = URLSession(configuration: .ephemeral, delegate: self, delegateQueue: .main)
        let task = session.dataTask(with: request) { _, response, error in
            DispatchQueue.main.async {
                guard self.origin == server else { return }
                guard error == nil, let http = response as? HTTPURLResponse, http.statusCode == 200,
                      let headers = http.allHeaderFields as? [String:String],
                      let cookie = HTTPCookie.cookies(withResponseHeaderFields: headers, for: server).first(where: { $0.name == "__Host-lfp_session" && $0.isSecure && $0.isHTTPOnly }) else {
                    self.showError("请核对服务地址、TLS 证书和成员凭证后重新连接。"); return
                }
                self.web.configuration.websiteDataStore.httpCookieStore.setCookie(cookie) { self.loadWorkspace() }
            }
        }
        lastRequest = task
        task.resume()
        session.finishTasksAndInvalidate()
    }

    func loadWorkspace() {
        guard let server = origin else { return }
        platform.mount(web,title:memberInbox ? "MeldLoop · 项目协调 Agent" : "MeldLoop · 成员协作")
        var parts = URLComponents(url: server.appendingPathComponent("pm/"), resolvingAgainstBaseURL: false)!
        var query = [URLQueryItem]()
        if !project.isEmpty { query.append(URLQueryItem(name:"project",value:project)) }
        if memberInbox { query += [URLQueryItem(name:"view",value:"inbox"), URLQueryItem(name:"agent",value:"1")] }
        platform.view.evaluateJavaScript("document.documentElement.dataset.theme") { theme, _ in
            guard self.origin == server, self.web.window === self.window else { return }
            if let theme = theme as? String, ["light","dark"].contains(theme) {
                query.append(URLQueryItem(name:"theme",value:theme))
            }
            parts.queryItems = query
            if let url = parts.url { self.loadedMemberEntry = self.memberInbox; self.web.load(URLRequest(url:url)) }
        }
    }

    func handle(_ challenge: URLAuthenticationChallenge, _ respond: (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        let space = challenge.protectionSpace
        guard let pin = pinnedDigest, origin?.host == "127.0.0.1", space.host == "127.0.0.1",
              space.port == (origin?.port ?? 443), space.authenticationMethod == NSURLAuthenticationMethodServerTrust,
              let trust = space.serverTrust else { respond(.performDefaultHandling,nil); return }
        guard let cert = (SecTrustCopyCertificateChain(trust) as? [SecCertificate])?.first,
              SHA256.hash(data: SecCertificateCopyData(cert) as Data).map({String(format:"%02x",$0)}).joined() == pin else {
            respond(.cancelAuthenticationChallenge,nil); return
        }
        respond(.useCredential, URLCredential(trust: trust))
    }
    func urlSession(_ session: URLSession, didReceive challenge: URLAuthenticationChallenge, completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        handle(challenge, completionHandler)
    }
    func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse, newRequest request: URLRequest, completionHandler: @escaping (URLRequest?) -> Void) {
        completionHandler(nil)
    }
    func webView(_ webView: WKWebView, didReceive challenge: URLAuthenticationChallenge, completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        handle(challenge, completionHandler)
    }
    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction, decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        guard let url = action.request.url, let server = origin, url.scheme == server.scheme, url.host == server.host,
              (url.port ?? 443) == (server.port ?? 443) else { decisionHandler(.cancel); return }
        if action.navigationType == .linkActivated && action.targetFrame?.isMainFrame == true && url.path == "/desktop/platform" {
            decisionHandler(.cancel); openPlatform(); return
        }
        decisionHandler(.allow)
    }
    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        if (error as NSError).code != NSURLErrorCancelled { showError("工作台服务暂不可达。请启动服务，或从应用菜单重新连接。") }
    }
    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { true }
}

let application = NSApplication.shared
let client = Client()
application.setActivationPolicy(.regular)
application.delegate = client
application.run()
