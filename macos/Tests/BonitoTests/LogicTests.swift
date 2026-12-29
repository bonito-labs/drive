import AppKit
import Foundation
import Testing
@testable import Bonito
@testable import BonitoKit

@Suite struct JoinLinkTests {
    @Test(arguments: [
        "https://nas.example:7421/join#abc.def", " 'https://nas.example/join#abc' \n",
        "http://127.0.0.1:7420/join#abc", "https://example.com/drive/join#abc", "https://nas/signin#a",
    ])
    func accepts(link: String) throws {
        #expect(try JoinLink.check(link).hasPrefix("http"))
    }

    @Test(arguments: [
        "", "nas.example/join#a", "ftp://nas/join#a", "bonito://join#a", "file:///join#a", "https:///join#a",
        "https://nas/device#a", "https://nas/join", "https://nas/join#", "https://u:p@nas/join#a",
        "https://nas/join#a b", "--insecure",
    ])
    func rejects(link: String) {
        #expect(throws: JoinLink.Invalid.self) { try JoinLink.check(link) }
    }
}

@Suite struct WebTests {
    private let origin = Origin(URL(string: "http://127.0.0.1:7420/")!)!

    @Test(arguments: [
        ("http://127.0.0.1:7420/files/a", false, false, Navigation.allow),
        ("http://127.0.0.1:7420/v1/x?download=1", true, true, .download),
        ("blob:http://127.0.0.1:7420/1234", true, true, .download),
        ("about:blank", false, false, .allow),
        ("https://example.com/", true, false, .openOutside(URL(string: "https://example.com/")!)),
        ("mailto:a@example.com", true, false, .openOutside(URL(string: "mailto:a@example.com")!)),
        ("https://example.com/", false, false, .block),
        ("http://127.0.0.1:7421/", false, false, .block),
        ("https://127.0.0.1:7420/", false, false, .block),
        ("http://127.0.0.1.evil.example:7420/", false, false, .block),
        ("file:///etc/passwd", true, false, .block),
        ("javascript:alert(1)", true, false, .block),
        ("smb://host/share", true, true, .block),
    ])
    func policy(url: String, asked: Bool, download: Bool, expected: Navigation) {
        #expect(Navigation.decide(url: URL(string: url)!, origin: origin, asked: asked, download: download) == expected)
    }

    @Test func downloadNames() {
        let free: (String) -> Bool = { _ in false }
        #expect(downloadName("../../.zshrc", taken: free) == "-..-.zshrc")
        #expect(downloadName(".hidden", taken: free) == "hidden")
        #expect(downloadName("a/b:c\u{202E}.txt", taken: free) == "a-b-c-.txt")
        #expect(downloadName("...", taken: free) == "download")
        #expect(downloadName("notes.md", taken: ["notes.md", "notes 2.md"].contains) == "notes 3.md")
        #expect(downloadName("README", taken: ["README"].contains) == "README 2")
        #expect(downloadName(String(repeating: "é", count: 300) + ".md", taken: free).utf8.count <= 203)
    }

    @Test func consoleLinkUsesTheAddressThatWorks() throws {
        let server = URL(string: "https://nas.local:7421")!
        let pin = String(repeating: "a", count: 52)
        let link = try #require(ConsoleLink(printed: "https://192.168.1.9:7421/signin#code.\(pin)\n", server: server))
        #expect(link.url.absoluteString == "https://nas.local:7421/signin#code")
        #expect(link.fingerprint == pin)
        #expect(ConsoleLink(printed: "file:///signin#a", server: server) == nil)
        #expect(ConsoleLink(printed: "https://nas/join#a", server: server) == nil)
    }

    /// Made with openssl; the fingerprint is `openssl pkey -pubin -outform der | sha256` in base32.
    @Test func fingerprintOfACertificate() throws {
        let der = try #require(Data(base64Encoded: "MIIBbTCCAROgAwIBAgIUQWw33UVl4WxO5dNwtBKB/y+R6L4wCgYIKoZIzj0EAwIwDDEKMAgGA1UEAwwBdDAeFw0yNjEyMjUwOTEyNDNaFw0yNjEyMjcwOTEyNDNaMAwxCjAIBgNVBAMMAXQwWTATBgcqhkjOPQIBBggqhkjOPQMBBwNCAASOaxKz8wD1VNOyKwViUI/yDL6czEDkxMMD2FzBfErNJv2hs2jl7S5OOyM5cjfW7K3/7ybg8t8tk9zcWaJIffNpo1MwUTAdBgNVHQ4EFgQUfymT9M4AdfSKG5TUsWlsUReXpjQwHwYDVR0jBBgwFoAUfymT9M4AdfSKG5TUsWlsUReXpjQwDwYDVR0TAQH/BAUwAwEB/zAKBggqhkjOPQQDAgNIADBFAiAFZeqxS/uZusLfAof/88uNdjn5kksicAR4d2RxPzO9IwIhANgYu0LRZXWgx15g8KuWsFsPHz/2DFkJCeknDPbtatKu"))
        #expect(Pin.fingerprint(certificate: der) == "mdgg3b7hhi77pl7s7sraf7wn4oazqaw2m7mck3km57mmoczi46ma")
        #expect(Pin.fingerprint(certificate: der.prefix(40)) == nil)
    }
}

/// WebKit calls optional methods by selector: a misspelled one would silently never run.
@MainActor @Test(arguments: [
    "webView:didFinishNavigation:", "webView:didFailProvisionalNavigation:withError:",
    "webView:didReceiveAuthenticationChallenge:completionHandler:",
    "webView:decidePolicyForNavigationAction:decisionHandler:", "webView:decidePolicyForNavigationResponse:decisionHandler:",
    "webView:navigationAction:didBecomeDownload:", "webView:navigationResponse:didBecomeDownload:",
    "download:decideDestinationUsingResponse:suggestedFilename:completionHandler:", "download:didFailWithError:resumeData:",
    "webView:runOpenPanelWithParameters:initiatedByFrame:completionHandler:",
    "webView:didCommitNavigation:", "webViewWebContentProcessDidTerminate:",
    "userContentController:didReceiveScriptMessage:", "windowShouldClose:",
    "webView:runJavaScriptAlertPanelWithMessage:initiatedByFrame:completionHandler:",
    "webView:runJavaScriptConfirmPanelWithMessage:initiatedByFrame:completionHandler:",
    "webView:runJavaScriptTextInputPanelWithPrompt:defaultText:initiatedByFrame:completionHandler:",
])
func theConsoleAnswersWebKit(selector: String) {
    #expect(ConsoleWindow.instancesRespond(to: NSSelectorFromString(selector)))
}

@MainActor @Test func driveCommandsLiveInTheApp() throws {
    _ = NSApplication.shared
    let delegate = AppDelegate()
    let menu = Bonito.mainMenu(delegate)
    let app = try #require(menu.items.first?.submenu)
    let settings = try #require(app.items.first { $0.keyEquivalent == "," })
    #expect(settings.target === delegate)
    #expect(settings.action == #selector(AppDelegate.showSettings(_:)))
    #expect(app.items.contains { $0.action == #selector(NSApplication.terminate(_:)) && $0.keyEquivalent == "q" })
    let drive = try #require(menu.items.first { $0.submenu?.title == "Drive" }?.submenu)
    #expect(drive.delegate === delegate)
    #expect(!drive.autoenablesItems)
    #expect(menu.items.contains { $0.submenu?.title == "Edit" })
}
