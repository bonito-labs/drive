import Foundation
import Testing
@testable import BonitoKit

@Suite struct ReusedNameTests {
    private func status(_ pairs: [[String: String]]? = nil) throws -> AppStatus {
        var state: [String: Any] = ["state": "connected"]
        state["reused"] = pairs
        let data = try JSONSerialization.data(withJSONObject: state)
        let mount = AppStatus.Mount(server: "studio", drive: "Notes", id: "d", folder: "/f",
                                    status: try JSONDecoder().decode(AppStatus.Mount.State.self, from: data))
        return AppStatus(servers: [.init(name: "studio", url: "https://studio.invalid", drives: [.init(id: "d", name: "Notes")])],
                         mounts: [mount])
    }

    private func shown(_ status: AppStatus) -> Shown {
        Shown.of(status, Activity(), saving: Unsent.of(status))
    }

    @Test func comparesSeparateFilesWithoutOpeningConflictCopies() throws {
        let folder = String(repeating: "long folder/", count: 8)
        let old = folder + "draft.md", moved = folder + "archive/draft.md"
        var input = try status([["path": old, "moved": moved]])
        input.servers[0].drives = [] // The live mount can be ahead of the server list.
        let view = shown(input)
        #expect(view.line == "Saved separately. Compare files.")
        #expect(view.icon == .attention)
        #expect(view.needs.count == 1)
        let item = try #require(view.needs.first)
        #expect(item.text.contains("draft.md"))
        guard case .message(let detail) = item.page else {
            Issue.record("Expected comparison guidance for two separate files")
            return
        }
        #expect(detail.contains("Notes (studio)"))
        #expect(detail.contains(old) && detail.contains(moved))
        #expect(detail.contains("may contain overlapping edits"))
        #expect(detail.contains("copy the changes you want") && detail.contains("keep both"))
    }

    @Test func notifiesOncePerPairAndClearsWhenTheNoticeExpires() throws {
        let pairs = [["path": "a", "moved": "b c"], ["path": "a b", "moved": "c"]]
        let items = shown(try status(pairs)).needs
        let start = Date(timeIntervalSince1970: 0)
        var telling = Telling()
        telling.heard(items, now: start)
        #expect(telling.due(now: start + 4) == nil)
        #expect(telling.due(now: start + 5)?.count == 2)
        telling.heard(items, now: start + 6)
        #expect(telling.due(now: start + 12) == nil)
        for clear in [try status(), try status([])] {
            #expect(shown(clear) == Shown(icon: .normal, line: "Everything is saved"))
        }
    }

    @Test func preservesSyncProgressAndRealConflictRoutes() throws {
        var input = try status([["path": "a\n\u{202e}b", "moved": "folder/c\u{2028}d"]])
        input.mounts[0].unsent = 1
        #expect(shown(input).line == "Saving 1 file")
        input.mounts[0].status?.state = "offline"
        #expect(shown(input).line == "Offline. 1 change waits on this Mac.")
        input.mounts[0].status?.state = "connected"
        input.mounts[0].status?.problems = [.init(path: "large", message: "too large")]
        input.mounts[0].status?.conflicts = ["plan (conflict Ada 2026-12-25).md"]
        let view = shown(input)
        #expect(view.line == "Not everything is saved")
        try #require(view.needs.count == 3)
        #expect(view.needs[0].page == .reveal("/f"))
        let drive = try #require(DriveRef.all(input).first)
        #expect(view.needs[1].page == .console("needs", drive))
        #expect(view.needs[2].text == "ab and cd were saved separately")
        guard case .message(let detail) = view.needs[2].page else {
            Issue.record("Separate files must stay out of the conflict-copy page")
            return
        }
        #expect(detail.contains("folder/cd") && !detail.contains("\u{202e}"))
    }
}
