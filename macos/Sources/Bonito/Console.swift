import AppKit
import BonitoKit
@preconcurrency import WebKit

@MainActor
final class ConsoleWindow: NSWindowController, NSWindowDelegate, WKNavigationDelegate, WKUIDelegate, WKDownloadDelegate, WKScriptMessageHandler {
    /// A store of the app's own, so a session lasts from one window to the next.
    private static let store = UUID(uuidString: "6F0C3B1E-7D0A-4C55-9C1B-2B7E5A0D9A41")!

    private let engine: Engine
    private let web: PageView
    private var origin: Origin?
    private var link: ConsoleLink?
    private var fingerprint: String?
    private var server: (name: String, address: URL)?
    /// The page to show once the one-use link has signed in.
    private var wanted: (page: URL, visit: WKBackForwardListItem?)?
    private var checking = false
    private var blank = true
    private var page: URL?
    private var opening: Task<Void, Never>?
    private var navigation: WKNavigation?
    private var failure: NSAlert?
    private var observation: NSKeyValueObservation?
    private var colors: (any NSObjectProtocol)?
    private let mode: TestMode
    /// Files the page is uploading now.
    private(set) var uploads = 0 { didSet { uploadsChanged() } }
    private var leave: Task<Void, Never>?
    var onUploads: (Int) -> Void = { _ in }
    /// The window is gone for good.
    var onClose: () -> Void = {}
    var onReviewed: (_ server: String, _ address: URL, _ review: PageMessage.Review) -> Void = { _, _, _ in }
    var currentURL: URL? { web.url }

    init(engine: Engine, mode: TestMode) {
        self.engine = engine
        self.mode = mode
        let configuration = WKWebViewConfiguration()
        configuration.websiteDataStore = mode.quiet ? mode.testStore : WKWebsiteDataStore(forIdentifier: Self.store)
        // The server names this window's access by it.
        configuration.applicationNameForUserAgent = "BonitoDrive/1"
        // A hidden window still uploads.
        configuration.preferences.inactiveSchedulingPolicy = .none
        web = PageView(frame: .zero, configuration: configuration)
        let window = PageWindow(contentRect: NSRect(x: 0, y: 0, width: 1100, height: 720))
        window.title = "Bonito Drive"
        window.backgroundColor = Look.paper
        window.isReleasedWhenClosed = false
        window.contentMinSize = NSSize(width: 640, height: 400)
        super.init(window: window)

        window.delegate = self
        web.configuration.userContentController.add(Relay(self), name: "bonito")
        web.navigationDelegate = self
        web.uiDelegate = self
        web.underPageBackgroundColor = Look.paper
        web.translatesAutoresizingMaskIntoConstraints = false
        let content = window.contentView!
        content.addSubview(web)
        NSLayoutConstraint.activate([
            web.topAnchor.constraint(equalTo: content.topAnchor), web.bottomAnchor.constraint(equalTo: content.bottomAnchor),
            web.leadingAnchor.constraint(equalTo: content.leadingAnchor), web.trailingAnchor.constraint(equalTo: content.trailingAnchor),
        ])
        observation = web.observe(\.url) { [weak self] _, _ in
            MainActor.assumeIsolated { self?.moved() }
        }
        colors = NotificationCenter.default.addObserver(forName: NSColor.systemColorsDidChangeNotification, object: nil, queue: .main) { [weak self] _ in
            MainActor.assumeIsolated { self?.tint() }
        }
        tint()
        window.center()
        if !mode.quiet { window.setFrameAutosaveName("console") }
    }

    required init?(coder: NSCoder) { nil }

    /// Gives the page the person's accent colour: now, and before it draws the next time it loads.
    private func tint() {
        let script = "document.documentElement.style.setProperty('--system-accent', '\(accentHex(web.effectiveAppearance))')"
        let content = web.configuration.userContentController
        content.removeAllUserScripts()
        content.addUserScript(WKUserScript(source: script, injectionTime: .atDocumentStart, forMainFrameOnly: true, in: .defaultClient))
        if web.url != nil { web.evaluateJavaScript(script, in: nil, in: .defaultClient) }
    }

    /// The page as it is now, without the window's buttons.
    func picture() async -> NSBitmapImageRep? {
        let image = try? await web.takeSnapshot(configuration: nil)
        return image?.tiffRepresentation.flatMap(NSBitmapImageRep.init(data:))
    }

    /// For a test's script.
    func evaluate(_ code: String) async -> String {
        do {
            let result = try await web.callAsyncJavaScript(code, contentWorld: .page)
            return result.map { "\($0)" } ?? "nothing"
        } catch {
            return "error \((error as NSError).userInfo["WKJavaScriptExceptionMessage"] ?? error.localizedDescription)"
        }
    }

    /// Without a specific drive, the console uses the person's Open at startup choice.
    static func route(_ view: String?, path: String = "", drive: String?) -> String {
        guard let drive else { return view ?? "" }
        return "\(view ?? "files")/\(drive)" + (path.isEmpty ? "" : "/\(path)")
    }

    /// Use the same escaping for a new window and pushState, including literal # and % in Finder names.
    static func destination(_ path: String, at address: URL) -> (page: URL, route: String) {
        let page = address.appending(path: path)
        return (page, page.path(percentEncoded: true))
    }

    /// An empty path leaves the page as it is when the window already shows this server.
    func open(_ path: String, server name: String, at address: URL) {
        if let window { mode.present(window) }
        leave?.cancel()
        opening?.cancel()
        dismissFailure()
        server = (name, address)
        wanted = nil
        let (page, route) = Self.destination(path, at: address)
        // A window that already shows this server moves within the page, so uploads carry on.
        if !blank, let here = web.url, Origin(here) == Origin(address), here.path != "/signin", !web.isLoading {
            if !path.isEmpty { go(route) }
            checkSession()
            return
        }
        load(page)
    }

    private func load(_ page: URL) {
        guard let server else { return }
        self.page = page
        navigation = nil
        if blank { web.stopLoading() }
        opening = Task { [weak self, engine] in
            do {
                // Asked for every time: it also says which certificate the server may show.
                let link = try await engine.consoleLink(server: server.name, at: server.address)
                guard let self, !Task.isCancelled else { return }
                self.link = link
                fingerprint = link.fingerprint
                origin = Origin(link.url)
                navigation = web.load(URLRequest(url: page))
            } catch {
                if !Task.isCancelled { self?.show(error.localizedDescription, retry: page) }
            }
        }
    }

    private func go(_ path: String) {
        // A current console can show settings over the active editor. Older ones use the route.
        let script = """
        if (/^[/](settings|people|access)[/]/.test(path) &&
            !dispatchEvent(new CustomEvent('bonito-settings', { detail: path, cancelable: true }))) return;
        history.pushState(null, '', path);
        dispatchEvent(new PopStateEvent('popstate'));
        """
        web.callAsyncJavaScript(script, arguments: ["path": path], in: nil, in: .defaultClient, completionHandler: nil)
    }

    /// When the session has ended, signs in again with a new link and returns to the same page.
    func checkSession() {
        guard !checking, wanted == nil, let server, let here = web.url, Origin(here) == origin, !web.isLoading else { return }
        checking = true
        Task {
            defer { checking = false }
            let status = try? await web.callAsyncJavaScript("return (await fetch('/v1/me')).status", contentWorld: .defaultClient) as? Int
            guard status == 401 else { return }
            var link = self.link
            // A link works once and not for long, so an old one is replaced.
            if let fresh = try? await engine.consoleLink(server: server.name, at: server.address) { link = fresh }
            guard let link else { return }
            self.link = nil
            // The page URL alone loses an open Settings panel and the identity of an edited file.
            let visit = web.backForwardList.currentItem
            let page = here.path == "/signin" ? server.address : here
            wanted = (page, visit?.url == page ? visit : nil)
            web.load(URLRequest(url: link.url))
        }
    }

    private func moved() {
        if let here = web.url { mode.log("page \(here.path)") }
        guard let target = wanted, let here = web.url, here.path != "/signin" else { return }
        wanted = nil
        if let visit = target.visit, web.go(to: visit) != nil { return }
        web.load(URLRequest(url: target.page))
    }

    private func dismissFailure() {
        guard let alert = failure else { return }
        failure = nil
        window?.endSheet(alert.window)
    }

    private func show(_ message: String, retry page: URL? = nil, untrusted: Bool = false) {
        mode.log("console error \(message)")
        guard !mode.quiet, let window else { return }
        let retryPage = blank && uploads == 0 ? page : nil
        if retryPage != nil { dismissFailure() }
        FailureAnswer.offer(message, page: retryPage, untrusted: untrusted, present: { question, answer in
            let alert = NSAlert()
            alert.messageText = question.title
            alert.informativeText = question.text ?? ""
            question.buttons.forEach { alert.addButton(withTitle: $0) }
            guard retryPage != nil else {
                alert.beginSheetModal(for: window)
                return
            }
            failure = alert
            alert.beginSheetModal(for: window) { [weak self, weak alert] response in
                guard let self, let alert, self.failure === alert else { return }
                self.failure = nil
                guard self.blank, self.uploads == 0 else { return }
                answer(response.rawValue - NSApplication.ModalResponse.alertFirstButtonReturn.rawValue)
            }
        }, retry: { [weak self] page in self?.load(page) }, close: { [weak self] in self?.end() })
    }

    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        let from = message.frameInfo.securityOrigin
        guard let origin, let asked = PageMessage(message.body, mainFrame: message.frameInfo.isMainFrame,
                                                  from: (from.protocol, from.host, from.port), origin: origin) else { return }
        switch asked {
        case .uploads(let count): if count != uploads { uploads = count }
        case .drag: web.dragWindow()
        case .zoom: (window as? PageWindow)?.titleBarDoubleClick()
        case .reviewed(let review):
            // While switching servers the window may still show the previous page.
            if let server, Origin(server.address) == origin { onReviewed(server.name, server.address, review) }
        }
    }

    private func uploadsChanged() {
        onUploads(uploads)
        leave?.cancel()
        guard uploads == 0, let window, !window.isVisible, !window.isMiniaturized else { return }
        leave = Task { [weak self] in
            try? await Task.sleep(for: .seconds(60))
            if !Task.isCancelled { self?.end() }
        }
    }

    func windowShouldClose(_ sender: NSWindow) -> Bool {
        if uploads == 0 {
            end()
        } else {
            sender.orderOut(nil)
        }
        return false
    }

    private func end() {
        mode.log("window gone")
        leave?.cancel()
        opening?.cancel()
        dismissFailure()
        web.navigationDelegate = nil
        colors.map(NotificationCenter.default.removeObserver)
        web.configuration.userContentController.removeScriptMessageHandler(forName: "bonito")
        window?.orderOut(nil)
        onClose()
    }

    /// A new document has no uploads of the old one.
    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation!) {
        blank = false
        self.navigation = nil
        dismissFailure()
        if uploads != 0 { uploads = 0 }
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        uploads = 0
        blank = true
        if let here = web.url, let server {
            page = here.path != "/signin" && Origin(here) == Origin(server.address) ? here : server.address
        }
        navigation = webView.reload()
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        checkSession()
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: any Error) {
        guard !blank || navigation === self.navigation else { return }
        wanted = nil
        let code = (error as NSError).code
        if (error as NSError).domain == NSURLErrorDomain && code != NSURLErrorCancelled {
            let untrusted = [NSURLErrorServerCertificateUntrusted, NSURLErrorServerCertificateHasUnknownRoot, NSURLErrorSecureConnectionFailed,
                             NSURLErrorServerCertificateHasBadDate, NSURLErrorServerCertificateNotYetValid].contains(code)
            show(untrusted ? "The server's certificate is not the one you joined with, or cannot be checked. Nothing was sent. Ask the server's owner for a new invite." : error.localizedDescription,
                 retry: page, untrusted: untrusted)
        }
    }

    func webView(_ webView: WKWebView, respondTo challenge: URLAuthenticationChallenge) async -> (URLSession.AuthChallengeDisposition, URLCredential?) {
        guard let origin else { return (.performDefaultHandling, nil) }
        return Pin.answer(challenge, origin: origin, fingerprint: fingerprint)
    }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
        guard let origin, let url = action.request.url else { return .cancel }
        let asked = action.navigationType == .linkActivated || action.targetFrame == nil
        switch Navigation.decide(url: url, origin: origin, asked: asked, download: action.shouldPerformDownload) {
        case .allow:
            // A new window has no frame to load in, so the page takes this one.
            if action.targetFrame == nil { web.load(action.request); return .cancel }
            return .allow
        case .download: return .download
        case .openOutside(let outside): mode.openOutside(outside); return .cancel
        case .block: return .cancel
        }
    }

    func webView(_ webView: WKWebView, decidePolicyFor response: WKNavigationResponse) async -> WKNavigationResponsePolicy {
        let disposition = (response.response as? HTTPURLResponse)?.value(forHTTPHeaderField: "Content-Disposition") ?? ""
        return disposition.lowercased().hasPrefix("attachment") || !response.canShowMIMEType ? .download : .allow
    }

    func webView(_ webView: WKWebView, navigationAction: WKNavigationAction, didBecome download: WKDownload) { download.delegate = self }
    func webView(_ webView: WKWebView, navigationResponse: WKNavigationResponse, didBecome download: WKDownload) { download.delegate = self }

    func download(_ download: WKDownload, decideDestinationUsing response: URLResponse, suggestedFilename: String) async -> URL? {
        let folder = FileManager.default.urls(for: .downloadsDirectory, in: .userDomainMask)[0]
        let name = downloadName(suggestedFilename) { FileManager.default.fileExists(atPath: folder.appending(path: $0).path) }
        mode.log("download \(folder.appending(path: name).path)")
        return folder.appending(path: name)
    }

    func download(_ download: WKDownload, didFailWithError error: any Error, resumeData: Data?) {
        show("The download did not finish. \(error.localizedDescription)")
    }

    func webView(_ webView: WKWebView, runOpenPanelWith parameters: WKOpenPanelParameters, initiatedByFrame frame: WKFrameInfo) async -> [URL]? {
        guard let window else { return nil }
        let panel = NSOpenPanel()
        panel.allowsMultipleSelection = parameters.allowsMultipleSelection
        panel.canChooseDirectories = parameters.allowsDirectories
        return await panel.beginSheetModal(for: window) == .OK ? panel.urls : nil
    }

    private func dialog(_ message: String, cancel: Bool, field: NSTextField? = nil) async -> Bool {
        guard !mode.quiet, let window else { return false }
        let alert = NSAlert()
        alert.messageText = message
        alert.accessoryView = field
        alert.addButton(withTitle: "OK")
        if cancel { alert.addButton(withTitle: "Cancel") }
        return await alert.beginSheetModal(for: window) == .alertFirstButtonReturn
    }

    func webView(_ webView: WKWebView, runJavaScriptAlertPanelWithMessage message: String, initiatedByFrame frame: WKFrameInfo) async {
        _ = await dialog(message, cancel: false)
    }

    func webView(_ webView: WKWebView, runJavaScriptConfirmPanelWithMessage message: String, initiatedByFrame frame: WKFrameInfo) async -> Bool {
        await dialog(message, cancel: true)
    }

    func webView(_ webView: WKWebView, runJavaScriptTextInputPanelWithPrompt prompt: String, defaultText: String?, initiatedByFrame frame: WKFrameInfo) async -> String? {
        let field = NSTextField(string: defaultText ?? "")
        field.frame.size.width = 260
        return await dialog(prompt, cancel: true, field: field) ? field.stringValue : nil
    }
}

/// WebKit keeps its message handlers, so it gets one that does not keep the window.
private final class Relay: NSObject, WKScriptMessageHandler {
    private weak var target: (any WKScriptMessageHandler)?
    init(_ target: any WKScriptMessageHandler) { self.target = target }
    func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage) {
        target?.userContentController(controller, didReceive: message)
    }
}
