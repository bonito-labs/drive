import AppKit
import BonitoKit
import Testing
import WebKit
@testable import Bonito

@MainActor @Suite struct StartupRouteTests {
    @Test func testWindowsKeepPreferencesOnlyForTheirOwnRun() throws {
        _ = NSApplication.shared
        let engine = Engine(binary: URL(filePath: "/nonexistent/bonito"), environment: [:])
        func store(_ mode: TestMode) throws -> WKWebsiteDataStore {
            let console = ConsoleWindow(engine: engine, mode: mode)
            defer { console.window?.performClose(nil) }
            let page = try #require(console.window?.contentView?.subviews.compactMap { $0 as? WKWebView }.first)
            return page.configuration.websiteDataStore
        }
        let quiet = ["BONITO_APP_QUIET": "1"]
        let run = TestMode(quiet)
        let first = try store(run)
        let reopened = try store(run)
        let anotherRun = try store(TestMode(quiet))
        #expect(!first.isPersistent)
        #expect(first === reopened)
        #expect(first !== anotherRun)
    }

    @Test func openingTheAppOrSettingsLeavesTheStartupDriveToTheConsole() {
        #expect(ConsoleWindow.route(nil, drive: nil) == "")
        #expect(ConsoleWindow.route("settings", drive: nil) == "settings")
    }

    @Test func aSpecificDriveTakesPrecedenceOverStartup() {
        #expect(ConsoleWindow.route(nil, drive: "studio") == "files/studio")
        #expect(ConsoleWindow.route("settings", drive: "studio") == "settings/studio")
        #expect(ConsoleWindow.route("access", drive: "proofs") == "access/proofs")
        #expect(ConsoleWindow.route("files", path: "Orders/Estimate.pdf", drive: "proofs") == "files/proofs/Orders/Estimate.pdf")
    }
}
