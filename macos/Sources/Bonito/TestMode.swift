import AppKit
import BonitoKit
import WebKit

/// BONITO_APP_QUIET=1: nothing takes the focus, nothing outside the app is touched, and a script may drive it.
@MainActor
final class TestMode {
    let quiet: Bool
    let script: [Script]
    /// Reopened test windows share the same preferences until the test app exits.
    private(set) lazy var testStore = WKWebsiteDataStore.nonPersistent()
    /// Where the server listens, so that a test never takes the usual port.
    let listen: String?
    private var answers: [String]

    init(_ environment: [String: String]) {
        quiet = environment["BONITO_APP_QUIET"] == "1"
        script = quiet ? Script.parse(environment["BONITO_APP_DO"] ?? "") : []
        listen = quiet ? environment["BONITO_APP_LISTEN"] : nil
        answers = (environment["BONITO_APP_ANSWERS"] ?? "").split(separator: ",").map(String.init)
    }

    func log(_ line: String) {
        if quiet { FileHandle.standardError.write(Data((line + "\n").utf8)) }
    }

    /// Shows a window: in front and active for a person, behind everything for a test.
    func present(_ window: NSWindow) {
        if quiet {
            window.orderFrontRegardless()
            window.orderBack(nil)
        } else {
            window.makeKeyAndOrderFront(nil)
            NSApp.activate()
        }
    }

    func save(_ image: NSBitmapImageRep, to file: String) {
        let written = (try? image.representation(using: .png, properties: [:])?.write(to: URL(filePath: file))) != nil
        log("\(written ? "shot" : "no shot") \(file)")
    }

    /// A link, a folder: to the person's own programs, which a test must not start.
    func openOutside(_ url: URL) {
        if quiet { log("open outside \(url.absoluteString)") } else { NSWorkspace.shared.open(url) }
    }

    /// The number of the button: asked of the person, or taken from BONITO_APP_ANSWERS (button titles).
    func ask(_ question: Question) -> Int {
        if quiet {
            let answer = answers.isEmpty ? 0 : question.buttons.firstIndex(of: answers.removeFirst()) ?? 0
            log("alert \(question.title) \(question.buttons) -> \(question.buttons[answer])")
            return answer
        }
        NSApp.activate()
        let alert = NSAlert()
        alert.messageText = question.title
        alert.informativeText = question.text ?? ""
        question.buttons.forEach { alert.addButton(withTitle: $0) }
        return alert.runModal().rawValue - NSApplication.ModalResponse.alertFirstButtonReturn.rawValue
    }
}
