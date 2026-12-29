import Foundation
import Testing
@testable import BonitoKit

@Suite struct SettingsTests {
    @Test func keptPrivateWhereTheBinaryKeepsItsConfig() throws {
        #expect(Settings.folder(["BONITO_HOME": "/x", "HOME": "/h"])?.path == "/x")
        #expect(Settings.folder(["HOME": "/h"])?.path == "/h/Library/Application Support/bonito")
        let folder = try temporaryFolder().appending(path: "new")
        #expect(Settings.load(folder) == Settings())
        var settings = Settings()
        settings.hidden = ["mac/d"]
        settings.quitStops = false
        try settings.save(folder)
        try settings.save(folder)
        #expect(Settings.load(folder) == settings)
        let mode = try FileManager.default.attributesOfItem(atPath: folder.appending(path: "app.json").path)[.posixPermissions] as? Int
        #expect(mode == 0o600)
        #expect(try FileManager.default.contentsOfDirectory(atPath: folder.path) == ["app.json"])
    }
}

@Suite struct OnlyOneTests {
    @Test func aSecondCopyDoesNotGetTheFolder() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "only-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        #expect(OnlyOne.claim(folder))
        #expect(!OnlyOne.claim(folder))
    }
}

@Suite struct ScriptTests {
    @Test func stepsAndOneDropForFilesInARow() {
        #expect(Script.parse("as:Mara,join:https://a/join#b.c,menu,click:Quit,js:/j,logout") == [.ownName("Mara"), .join("https://a/join#b.c"), .menu, .click("Quit"), .js("/j"), .logout])
        #expect(Script.parse("setup:Field notes,add:/a,add:/b c,wait:/go,quit") == [.setup("Field notes"), .add(["/a", "/b c"]), .wait("/go"), .quit])
    }
}

@Suite struct PageMessageTests {
    private let origin = Origin(URL(string: "http://127.0.0.1:7420/")!)!

    private func message(_ body: Any, main: Bool = true, scheme: String = "http", host: String = "127.0.0.1", port: Int = 7420) -> PageMessage? {
        PageMessage(body, mainFrame: main, from: (scheme, host, port), origin: origin)
    }

    @Test func onlyFromTheMainFrameOfTheConsole() {
        #expect(message(["uploads": 2]) == .uploads(2))
        #expect(message(["uploads": 0]) == .uploads(0))
        #expect(message(["drag": true]) == .drag)
        #expect(message(["zoom": true]) == .zoom)
        for body in [["uploads": 2], ["drag": true], ["zoom": true]] as [[String: Any]] {
            #expect(message(body, main: false) == nil)
            #expect(message(body, port: 7421) == nil)
            #expect(message(body, scheme: "https") == nil)
            #expect(message(body, host: "evil.example") == nil)
        }
        for body in [["drag": false], ["drag": 1], ["zoom": "yes"], ["close": true], ["drag": true, "zoom": true], [:]] as [[String: Any]] {
            #expect(message(body) == nil)
        }
    }

    @Test(arguments: [-1, 1_000_001, 1.5, true, "3", Double.nan] as [any Sendable])
    func onlyAWholeNumberInRange(value: any Sendable) {
        #expect(message(["uploads": value]) == nil)
        #expect(message([value]) == nil)
    }
}
