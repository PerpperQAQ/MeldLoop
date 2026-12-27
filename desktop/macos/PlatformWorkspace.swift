import AppKit
import WebKit
import CryptoKit

private struct LocalMember: Decodable {
    let origin: URL
    let project: String
    let cookie: String
    let newcomerCookie: String?
    let archiveProject: String?
    let archiveDecision: String?
    let archiveBundle: String?
    let certificateSHA256: String
}

private struct LocalPlatform: Decodable {
    let member: LocalMember?
    let adminCookie: String?
    let origin: URL
    let cookie: String
    let certificateSHA256: String
}

/// Hosts the original platform shell, including its nested native-chat workbench.
final class PlatformWorkspace: NSObject, WKNavigationDelegate, WKUIDelegate, WKDownloadDelegate, WKScriptMessageHandler {
    let view: WKWebView
    private let window: NSWindow
    private var helper: Process?
    private var local: LocalPlatform?
    var openCoordinator: (() -> Void)?
    private let memberView: WKWebView
    private let newcomerView: WKWebView
    private var pendingNewcomer = false
    private var pendingMember: Bool?
    private var mountedMember: WKWebView?
    private let split = NSView()
    private let hostClip = NSView()
    private var showingPane = false
    private var hostWidth: NSLayoutConstraint?
    private var railWidth: NSLayoutConstraint?
    private var paneLeading: NSLayoutConstraint?
    private var lastSampleEntry: Bool?
    private var hostTheme = "light"
    private var demoAdmin = false
    private var popups: [NSWindow] = []

    private let enterpriseDemo = Bundle.main.object(forInfoDictionaryKey: "MeldLoopEnterpriseDemo") as? Bool == true

    private let conversationDemo = Bundle.main.object(forInfoDictionaryKey: "MeldLoopConversationDemo") as? Bool == true
    private var autoPresent = CommandLine.arguments.contains("--play-booking-demo")
    private var nextConversation: Bool
    private var memberNavigation = UUID()

    init(window: NSWindow) {
        nextConversation = conversationDemo
        self.window = window
        let config = WKWebViewConfiguration()
        if #available(macOS 14, *) {
            if conversationDemo && autoPresent {
                config.preferences.inactiveSchedulingPolicy = .none
            }
            config.websiteDataStore = WKWebsiteDataStore(forIdentifier: UUID(uuidString:conversationDemo ? "D7B468BD-89ED-444C-AD1E-6B6FB1667421" : enterpriseDemo ? "731D5E38-DE0A-4CE1-B35D-C51D7576AE0F" : "C6B275CC-1ACB-4AAF-8057-2B8CBAB95D4F")!)
        } else { config.websiteDataStore = .nonPersistent() }
        config.userContentController.addUserScript(WKUserScript(source:"document.documentElement.dataset.meldloopDesktop='true'", injectionTime:.atDocumentEnd, forMainFrameOnly:true))
        if enterpriseDemo {
            config.userContentController.addUserScript(WKUserScript(
                source: "window.meldloopHasCoordinationSample = true; window.meldloopBookingLive = " + (conversationDemo ? "true":"false"),
                injectionTime: .atDocumentStart, forMainFrameOnly: true))
            config.userContentController.addUserScript(WKUserScript(
                source: "document.getElementById('coordMemberSample')?.removeAttribute('hidden')",
                injectionTime: .atDocumentEnd, forMainFrameOnly: true))
        }
        let isolated = WKWebViewConfiguration()
        isolated.websiteDataStore = .nonPersistent()
        isolated.userContentController.addUserScript(WKUserScript(source:"document.documentElement.dataset.meldloopMemberDesktop='true'",injectionTime:.atDocumentEnd,forMainFrameOnly:true))
        self.memberView = WKWebView(frame:.zero, configuration:isolated)
        let newcomer = WKWebViewConfiguration()
        newcomer.websiteDataStore = .nonPersistent()
        newcomer.userContentController.addUserScript(WKUserScript(source:"document.documentElement.dataset.meldloopMemberDesktop='true'",injectionTime:.atDocumentEnd,forMainFrameOnly:true))
        self.newcomerView = WKWebView(frame:.zero,configuration:newcomer)
        self.view = WKWebView(frame: .zero, configuration: config)
        super.init()
        config.userContentController.add(self, name:"workspacePane")
        view.navigationDelegate = self
        view.uiDelegate = self
        memberView.navigationDelegate = self
        newcomerView.navigationDelegate = self
    }

    // The platform owns the real rail, shortcuts, account menu and theme. Only
    // geometry and appearance cross this bridge. Each service owns its cookies.
    func mount(_ pane: WKWebView, title: String) {
        if helper == nil && local == nil { show() }
        installShell()
        if mountedMember !== pane {
            mountedMember?.removeFromSuperview()
            split.addSubview(pane)
            pane.translatesAutoresizingMaskIntoConstraints = false
            let leading = pane.leadingAnchor.constraint(equalTo:split.leadingAnchor, constant:railWidth?.constant ?? 70)
            paneLeading = leading
            NSLayoutConstraint.activate([leading,pane.trailingAnchor.constraint(equalTo:split.trailingAnchor),
                pane.topAnchor.constraint(equalTo:split.topAnchor),pane.bottomAnchor.constraint(equalTo:split.bottomAnchor)])
            mountedMember = pane
        }
        showingPane = true
        hostWidth?.isActive = false
        railWidth?.isActive = true
        pane.isHidden = false
        window.title = title
        view.evaluateJavaScript("window.MeldLoopPaneHost?.open()",completionHandler:nil)
        applyMemberTheme()
        window.makeFirstResponder(pane)
    }

    private func installShell() {
        if window.contentView !== split { window.contentView = split }
        guard hostClip.superview == nil else { return }
        split.wantsLayer = true
        hostClip.wantsLayer = true
        hostClip.layer?.masksToBounds = true
        split.addSubview(hostClip)
        hostClip.translatesAutoresizingMaskIntoConstraints = false
        hostClip.addSubview(view)
        view.translatesAutoresizingMaskIntoConstraints = false
        hostWidth = hostClip.widthAnchor.constraint(equalTo:split.widthAnchor)
        railWidth = hostClip.widthAnchor.constraint(equalToConstant:70)
        NSLayoutConstraint.activate([hostClip.leadingAnchor.constraint(equalTo:split.leadingAnchor),
            hostClip.topAnchor.constraint(equalTo:split.topAnchor),hostClip.bottomAnchor.constraint(equalTo:split.bottomAnchor),
            view.leadingAnchor.constraint(equalTo:hostClip.leadingAnchor),view.topAnchor.constraint(equalTo:split.topAnchor),
            view.heightAnchor.constraint(equalTo:split.heightAnchor),view.widthAnchor.constraint(equalTo:split.widthAnchor)])
        hostWidth?.isActive = true
    }

    private func applyMemberTheme() {
        mountedMember?.evaluateJavaScript("document.documentElement.dataset.theme='"+hostTheme+"';document.documentElement.dataset.meldloopPane='true'",completionHandler:nil)
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        if webView === view && showingPane { view.evaluateJavaScript("window.MeldLoopPaneHost?.open()",completionHandler:nil) }
        if webView === mountedMember { applyMemberTheme() }
    }

    func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage) {
        guard showingPane, message.webView === view, message.frameInfo.isMainFrame,
              let origin = local?.origin, message.frameInfo.securityOrigin.host == origin.host,
              message.frameInfo.securityOrigin.port == origin.port, message.frameInfo.securityOrigin.protocol == "https",
              let body = message.body as? [String:Any] else { return }
        if body["leave"] as? Bool == true { show(); return }
        if let x = body["edge"] as? Double, x.isFinite, x >= 0, x <= 360 {
            railWidth?.constant = CGFloat(x)
            paneLeading?.constant = CGFloat(x)
        }
        if let theme = body["theme"] as? String, ["light","dark"].contains(theme) {
            hostTheme = theme
            applyMemberTheme()
        }
    }

    func show() {
        pendingMember = nil
        window.title = "MeldLoop · 团队工作台"
        installShell()
        if showingPane {
            showingPane = false
            view.evaluateJavaScript("window.MeldLoopPaneHost?.close()",completionHandler:nil)
            mountedMember?.isHidden = true
            railWidth?.isActive = false
            hostWidth?.isActive = true
            window.makeFirstResponder(view)
        }
        if local != nil || helper != nil { return }
        let indicator = NSProgressIndicator()
        indicator.style = .spinning
        indicator.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(indicator)
        NSLayoutConstraint.activate([indicator.centerXAnchor.constraint(equalTo:view.centerXAnchor),indicator.centerYAnchor.constraint(equalTo:view.centerYAnchor)])
        indicator.startAnimation(nil)
        let task = Process(), pipe = Pipe()
        guard let script = Bundle.main.url(forResource: "local_workspace", withExtension:"py") else { indicator.removeFromSuperview(); failed(); return }
        let state = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
            .appendingPathComponent(conversationDemo ? "dev.meldloop.conversation-demo/Local" : enterpriseDemo ? "dev.meldloop.enterprise-demo/Local" : "dev.meldloop.workbench/LoopForgeLocal", isDirectory: true)
        task.executableURL = URL(fileURLWithPath:"/usr/bin/python3")
        task.arguments = [script.path,state.path] + (conversationDemo ? ["--conversation-demo"] : enterpriseDemo ? ["--enterprise-demo"] : [])
        task.standardOutput = pipe
        task.terminationHandler = { [weak self] _ in
            DispatchQueue.main.async {
                guard let self, self.helper === task else { return }
                self.helper = nil
                self.local = nil
                indicator.removeFromSuperview()
                if self.window.contentView === self.split { self.failed() }
            }
        }
        do {
            try task.run()
            helper = task
        } catch { indicator.removeFromSuperview(); failed(); return }
        DispatchQueue.global().async {
            let line = pipe.fileHandleForReading.availableData
            guard let config = try? JSONDecoder().decode(LocalPlatform.self, from:line),
                  config.origin.scheme == "https", config.origin.host == "127.0.0.1" else { return }
            DispatchQueue.main.async {
                guard self.helper === task else { return }
                self.local = config
                self.loadPlatform(config) {
                    indicator.removeFromSuperview()
                    if let inbox = self.pendingMember { _ = self.showMemberSample(inbox:inbox,newcomer:self.pendingNewcomer) }
                }
            }
        }
    }

    private var pendingCoordination = false
    func showConversationDemo() {
        guard enterpriseDemo else { return }
        nextConversation = true
        if conversationDemo { demoAdmin = false }
        pendingCoordination = false
        show()
        if let config = local { loadPlatform(config) {} }
    }

    func showProjectCoordinator() {
        nextConversation = false
        show()
        if let config = local, view.url?.host == config.origin.host {
            view.evaluateJavaScript("location.hash = '#/coordinator'", completionHandler:nil)
        } else { pendingCoordination = true }
    }

    func showDemoAccount(admin: Bool) {
        guard enterpriseDemo else { return }
        lastSampleEntry = nil
        nextConversation = false
        pendingCoordination = false
        demoAdmin = admin
        show()
        if let config = local { loadPlatform(config) {} }
    }

    private func loadPlatform(_ config: LocalPlatform, ready: @escaping () -> Void) {
        let admin = enterpriseDemo && demoAdmin
        guard let value = admin ? config.adminCookie : config.cookie else { failed(); return }
        let headers = ["Set-Cookie":"agentflow_user="+value+"; Path=/; Secure; HttpOnly; SameSite=Strict"]
        guard let cookie = HTTPCookie.cookies(withResponseHeaderFields:headers,for:config.origin).first else { failed(); return }
        view.configuration.websiteDataStore.httpCookieStore.setCookie(cookie) {
            guard self.demoAdmin == admin else { return }
            let auto = self.conversationDemo && self.autoPresent ? "&bookingAuto=1" : ""
            self.autoPresent = false
            let route = self.nextConversation ? "/?bookingTour=1"+auto+"#/collaboration" : self.pendingCoordination ? "/#/coordinator" : admin ? "/?desktop-account=admin#/projects" : self.enterpriseDemo ? "/#/observability/enterprise" : "/"
            self.pendingCoordination = false
            self.nextConversation = false
            self.view.load(URLRequest(url:URL(string:route,relativeTo:config.origin)!.absoluteURL,
                                      cachePolicy:.reloadIgnoringLocalCacheData))
            ready()
        }
    }

    func showMemberSample(inbox: Bool, newcomer: Bool = false, fixed: Bool = false, handoffIssue: UUID? = nil) -> Bool {
        guard enterpriseDemo else { return false }
        let navigation = UUID()
        memberNavigation = navigation
        pendingNewcomer = newcomer
        guard let member = local?.member else {
            show()
            pendingMember = inbox
            return true
        }
        guard member.origin.scheme == "https", member.origin.host == "127.0.0.1" else { failed(); return true }
        pendingMember = inbox
        let pane = newcomer ? newcomerView : memberView
        mount(pane, title:newcomer ? "MeldLoop · 新成员接手" : inbox ? "MeldLoop · 项目协调 Agent" : "MeldLoop · 成员协作")
        if !newcomer && !fixed && lastSampleEntry == inbox, memberView.url?.path.hasPrefix("/pm") == true { return true }
        guard let token = newcomer ? member.newcomerCookie : member.cookie else { failed(); return true }
        let headers = ["Set-Cookie":"__Host-lfp_session="+token+"; Path=/; Secure; HttpOnly; SameSite=Strict"]
        guard let cookie = HTTPCookie.cookies(withResponseHeaderFields:headers, for:member.origin).first else { failed(); return true }
        view.evaluateJavaScript("document.documentElement.dataset.theme") { theme, _ in
            guard self.memberNavigation == navigation && self.pendingMember == inbox && self.pendingNewcomer == newcomer else { return }
            pane.configuration.websiteDataStore.httpCookieStore.setCookie(cookie) {
                guard self.memberNavigation == navigation && self.pendingMember == inbox && self.pendingNewcomer == newcomer else { return }
                var url = URLComponents(url:member.origin.appendingPathComponent("pm/"),resolvingAgainstBaseURL:false)!
                var query = [URLQueryItem(name:"project",value:member.project)]
                if newcomer, let issue = handoffIssue {
                    query += [URLQueryItem(name:"view",value:"tasks"),URLQueryItem(name:"issue",value:issue.uuidString.lowercased()),URLQueryItem(name:"brief",value:"1")]
                }
                if fixed, let project = member.archiveProject {
                    query = [URLQueryItem(name:"project",value:project), URLQueryItem(name:"view",value:"delivery")]
                    if let decision = member.archiveDecision, let bundle = member.archiveBundle {
                        query += [URLQueryItem(name:"decision",value:decision), URLQueryItem(name:"bundle",value:bundle)]
                    }
                }
                if inbox { query += [URLQueryItem(name:"view",value:"inbox"), URLQueryItem(name:"agent",value:"1")] }
                if let theme = theme as? String, ["dark","light"].contains(theme) { query.append(URLQueryItem(name:"theme",value:theme)) }
                url.queryItems=query
                if let target=url.url { if !newcomer { self.lastSampleEntry = fixed ? nil : inbox }; pane.load(URLRequest(url:target)) }
            }
        }
        return true
    }

    func stop() {
        let proc = helper
        helper = nil
        if proc?.isRunning == true { proc?.terminate() }
    }

    private func failed() {
        let alert = NSAlert()
        alert.messageText = "MeldLoop 工作台未能启动"
        alert.informativeText = "可从工作区菜单重新打开。服务日志保存在本机工作台的数据目录。"
        alert.beginSheetModal(for:window)
    }

    func webView(_ webView: WKWebView, didReceive challenge: URLAuthenticationChallenge, completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        let s = challenge.protectionSpace
        let origin = (webView === memberView || webView === newcomerView) ? local?.member?.origin : local?.origin
        let pin = (webView === memberView || webView === newcomerView) ? local?.member?.certificateSHA256 : local?.certificateSHA256
        guard let origin = origin, let pin = pin, s.authenticationMethod == NSURLAuthenticationMethodServerTrust,
              s.host == origin.host, s.port == origin.port, let trust = s.serverTrust else {
            completionHandler(.performDefaultHandling,nil); return
        }
        guard let cert = (SecTrustCopyCertificateChain(trust) as? [SecCertificate])?.first,
              SHA256.hash(data:SecCertificateCopyData(cert) as Data).map({String(format:"%02x",$0)}).joined() == pin else {
            completionHandler(.cancelAuthenticationChallenge,nil); return
        }
        completionHandler(.useCredential,URLCredential(trust:trust))
    }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction, decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        let bound = (webView === memberView || webView === newcomerView) ? local?.member?.origin : local?.origin
        guard let url = action.request.url, let origin = bound else { decisionHandler(.cancel); return }
        let sameOrigin = url.scheme == origin.scheme && url.host == origin.host && url.port == origin.port
        if sameOrigin && action.navigationType == .linkActivated && action.targetFrame?.isMainFrame == true {
            if enterpriseDemo && webView === view {
                switch url.path {
                case "/desktop/reopen-conversation-demo" where conversationDemo:
                    decisionHandler(.cancel)
                    let open = Process()
                    open.executableURL = URL(fileURLWithPath:"/usr/bin/open")
                    open.arguments = ["-n", Bundle.main.bundlePath]
                    do { try open.run(); NSApp.terminate(nil) } catch { failed() }
                    return
                case "/desktop/conversation-demo":
                    decisionHandler(.cancel); showConversationDemo(); return
                case "/desktop/fixed-sample":
                    decisionHandler(.cancel); _ = showMemberSample(inbox:false, fixed:true); return
                case "/desktop/newcomer-sample":
                    let id = URLComponents(url:url,resolvingAgainstBaseURL:false)?.queryItems?.first(where:{$0.name=="issue"})?.value
                    let issue = id.flatMap { UUID(uuidString:$0) }
                    decisionHandler(.cancel); _ = showMemberSample(inbox:false, newcomer:true, handoffIssue:issue); return
                case "/desktop/enterprise-sample":
                    decisionHandler(.cancel); showDemoAccount(admin:false); return
                default: break
                }
            }
            if enterpriseDemo && webView === view && url.path == "/desktop/member-coordination-sample" {
                decisionHandler(.cancel)
                _ = showMemberSample(inbox: true)
                return
            }
            if webView === view && url.path == "/desktop/coordinator" {
                decisionHandler(.cancel); openCoordinator?(); return
            }
            if (webView === memberView || webView === newcomerView) && url.path == "/desktop/platform" {
                decisionHandler(.cancel); show(); return
            }
        }
        let sandboxContent = url.absoluteString == "about:blank" || url.scheme == "blob" || (action.targetFrame?.isMainFrame == false && url.scheme == "data")
        if sameOrigin || sandboxContent { decisionHandler(action.shouldPerformDownload ? .download : .allow); return }
        if action.navigationType == .linkActivated, ["https","http"].contains(url.scheme) { NSWorkspace.shared.open(url) }
        decisionHandler(.cancel)
    }

    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration, for action: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        guard action.targetFrame == nil else { return nil }
        let child = WKWebView(frame:.zero, configuration:configuration)
        child.navigationDelegate = self
        child.uiDelegate = self
        let popup = NSWindow(contentRect:window.frame,styleMask:[.titled,.closable,.resizable,.miniaturizable],backing:.buffered,defer:false)
        popup.title = "MeldLoop · 工作区"
        popup.isReleasedWhenClosed = false
        popup.contentView = child
        popups.append(popup)
        NotificationCenter.default.addObserver(self,selector:#selector(closed(_:)),name:NSWindow.willCloseNotification,object:popup)
        popup.makeKeyAndOrderFront(nil)
        return child
    }
    @objc private func closed(_ note: Notification) {
        guard let popup = note.object as? NSWindow else { return }
        NotificationCenter.default.removeObserver(self,name:NSWindow.willCloseNotification,object:popup)
        popups.removeAll { $0 === popup }
    }
    func webViewDidClose(_ webView: WKWebView) { webView.window?.close() }
    func webView(_ webView: WKWebView, runJavaScriptConfirmPanelWithMessage message:String, initiatedByFrame frame:WKFrameInfo, completionHandler:@escaping (Bool)->Void) {
        let alert = NSAlert()
        alert.messageText = message
        alert.addButton(withTitle:"确定")
        alert.addButton(withTitle:"取消")
        alert.beginSheetModal(for:webView.window ?? window) { completionHandler($0 == .alertFirstButtonReturn) }
    }
    func webView(_ webView: WKWebView, runOpenPanelWith parameters: WKOpenPanelParameters, initiatedByFrame frame:WKFrameInfo, completionHandler:@escaping ([URL]?)->Void) {
        let panel = NSOpenPanel()
        panel.allowsMultipleSelection = parameters.allowsMultipleSelection
        panel.canChooseDirectories = parameters.allowsDirectories
        panel.beginSheetModal(for:webView.window ?? window) { completionHandler($0 == .OK ? panel.urls : nil) }
    }
    func webView(_ webView: WKWebView, navigationAction: WKNavigationAction, didBecome download: WKDownload) { download.delegate = self }
    func webView(_ webView: WKWebView, navigationResponse: WKNavigationResponse, didBecome download: WKDownload) { download.delegate = self }
    func download(_ download: WKDownload, decideDestinationUsing response: URLResponse, suggestedFilename: String, completionHandler: @escaping (URL?)->Void) {
        let panel = NSSavePanel()
        panel.nameFieldStringValue = suggestedFilename
        panel.beginSheetModal(for:window) { completionHandler($0 == .OK ? panel.url : nil) }
    }
}
