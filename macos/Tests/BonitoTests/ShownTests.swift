import Foundation
import Testing
@testable import BonitoKit

private typealias Mount = AppStatus.Mount
private let url = "http://127.0.0.1:1"

private func status(holds: [AppStatus.Hold] = [], code: String? = nil, state: Mount.State = .init(), unsent: Int = 0, running: Bool = true) -> AppStatus {
    AppStatus(running: running ? .init(url: url) : nil,
              servers: [.init(name: "studio", url: url, local: true, code: code, error: code, drives: code == nil ? [.init(id: "d", name: "Notes", holds: holds)] : [])],
              mounts: [.init(server: "studio", drive: "Notes", id: "d", folder: "/f", unsent: unsent, status: state)])
}

private func shown(_ status: AppStatus?, _ change: (inout Activity) -> Void = { _ in }) -> Shown {
    var doing = Activity()
    change(&doing)
    return Shown.of(status, doing, saving: Unsent.of(status))
}

@Suite struct ShownTests {
    @Test func lines() {
        let cases: [(Shown, String, Icon)] = [
            (shown(status()), "Everything is saved", .normal),
            (shown(status(state: .init(unsentPaths: ["a/plan.md"]), unsent: 1)), "Saving plan.md", .working),
            (shown(status(unsent: 3)), "Saving 3 files", .working),
            (shown(status(state: .init(state: "offline"), unsent: 3)), "Offline. 3 changes wait on this Mac.", .offline),
            (shown(status(code: "unavailable")), "Offline", .offline),
            (shown(status(code: "unavailable", running: false)), "Starting…", .working),
            (shown(nil), "Starting…", .working),
            (shown(AppStatus()), "Not set up yet", .normal),
            (shown(status()) { $0.uploads = 2 }, "Uploading 2 files", .working),
            (shown(status()) { $0.adding = 3 }, "Adding 3 files", .working),
            (shown(status()) { $0.added = "Added photo.jpg" }, "Added photo.jpg", .normal),
            (shown(status()) { $0.quitting = true }, "Saving before quitting…", .working),
        ]
        for (got, line, icon) in cases {
            #expect(got.line == line)
            #expect(got.icon == icon, "\(line)")
        }
    }

    @Test func sharedStorageTroubleIsOneQuietLine() {
        var with = status()
        let text = "This computer is offline, or abc.supabase.co does not answer. You can still read your files."
        with.running?.notice = text
        let got = shown(with)
        #expect(got.noticeLine == "This computer is offline, or abc.supabase.co does not answer")
        #expect(got.notice == text)
        #expect(got.icon == .normal && got.needs.isEmpty)
        #expect(shown(status()).noticeLine == nil)
    }

    @Test func nothingIsSavedOrSavingWhileSignedOut() {
        let ended = Mount.State(state: "signed_out")
        #expect(shown(status(state: ended, unsent: 1)).line == "Signed out. 1 change waits on this Mac.")
        #expect(shown(status(state: ended)).line == "Signed out")
        // The mount may be gone; the server still says no.
        #expect(shown(status(code: "unauthorized", unsent: 2, running: false)).line == "Signed out. 2 changes wait on this Mac.")
        #expect(shown(status(code: "unauthorized", running: false)).line == "Signed out")
    }

    @Test func signingInAgainLeadsWhereItCanBeDone() {
        #expect(shown(status(state: .init(state: "signed_out"))).needs[0].page == .signIn(server: "studio", own: true))
        #expect(shown(status(code: "unauthorized", running: false)).needs[0].page == .signIn(server: "studio", own: false))
    }

    @Test func needsInOrder() {
        let state = Mount.State(state: "signed_out",
                                problems: [.init(path: "x/budget.xlsx", message: "too large")],
                                conflicts: ["docs/plan (conflict Ada 2026-12-25).md"])
        let got = shown(status(holds: [.init(id: "h", by: "Helper", files: 60)], state: state, unsent: 1)) {
            $0.troubles = ["The mount stopped."]
        }
        #expect(got.needs.map(\.text) == [
            "Helper wants to delete 60 files", "Sign in to your drive again", "budget.xlsx cannot be saved: too large",
            "plan.md has a second version", "The mount stopped.",
        ])
        #expect(got.icon == .attention)
        #expect(got.line == "Not everything is saved", "a refused file is not being saved")
        #expect(got.needs[2].page == .reveal("/f"))
    }

    @Test func aDriveThatIsGoneIsNotSaving() {
        let here = shown(status(state: .init(state: "closed", unsentPaths: ["report.txt"]), unsent: 1))
        #expect(here.line == "Not everything is saved" && here.icon == .attention)
        #expect(here.needs.map(\.text) == ["Notes is not there any more, 1 change waits"])
        // After a restart its folder is not there either.
        var later = status(unsent: 2)
        later.servers[0].drives = [.init(id: "other", name: "Other")]
        later.mounts[0].on = false
        #expect(shown(later).needs.map(\.text) == ["Notes is not there any more, 2 changes wait"])
        // The list of drives is older than a folder that was just made.
        later.mounts[0].on = true
        #expect(shown(later).needs.isEmpty)
    }

    @Test func whatIsLeftInADriveTakenOutOfFinderIsSaid() {
        var out = status(unsent: 1)
        out.mounts[0].on = false
        out.mounts[0].status = nil
        let hidden: Set<String> = ["studio/d"]
        var doing = Activity()
        doing.hidden = hidden
        let got = Shown.of(out, doing, saving: Unsent.of(out, hidden: hidden))
        #expect(got.line == "Not everything is saved" && got.icon == .attention)
        #expect(got.needs.map(\.text) == ["Put Notes back in Finder to save 1 change"])
    }

    @Test func manyRefusedFilesAreOneLineAndNotBeingSaved() {
        let many = (0..<20).map { AppStatus.Mount.State.Problem(path: "\($0)", message: "This drive is full.") }
        let got = shown(status(state: .init(problems: many.shuffled()), unsent: 25))
        #expect(got.line == "Not everything is saved")
        #expect(got.needs.map(\.text) == ["Many files cannot be saved: This drive is full."])
        let some = shown(status(state: .init(problems: Array(many.prefix(5).reversed())), unsent: 5))
        #expect(some.needs.map(\.text) == (0..<5).map { "\($0) cannot be saved: This drive is full." })
    }

    @Test func aBrokenHelperIsNotEverythingIsSaved() {
        let got = shown(status()) { $0.broken = "config.json cannot be read." }
        #expect(got.line == "Bonito Drive is not working" && got.icon == .attention)
        #expect(got.needs.map(\.text) == ["config.json cannot be read."])
    }

    @Test func rulesAndSeveralConflicts() {
        let got = shown(status(holds: [.init(id: "h", by: "Helper", files: 1, reason: "rule")], state: .init(conflicts: ["a", "b", "c"])))
        #expect(got.needs.map(\.text) == ["Helper's change waits for you", "3 files have a second version"])
        #expect(got.needs.map(\.page).allSatisfy { if case .console("needs", _) = $0 { true } else { false } })
    }

    @Test func textFromTheDriveIsCutAndCleaned() {
        #expect(clip("a\u{202E}b\nc\u{0007}\u{2066}") == "abc")
        #expect(clip(String(repeating: "é", count: 100)).count == 60)
        let got = shown(status(holds: [.init(id: "h", by: "evil\u{202E}\n" + String(repeating: "x", count: 500), files: 2)]))
        #expect(got.needs[0].text.count < 70)
        #expect(!got.needs[0].text.contains("\u{202E}"))
    }

    @Test func savingDoesNotFlicker() {
        var steady = Steady()
        let start = Date(timeIntervalSince1970: 0)
        let one = Unsent(count: 1, name: "a")
        func at(_ seconds: Double, _ value: Unsent?) -> Unsent? { steady.value(value, at: start + seconds) }
        #expect(at(0, one) == nil)
        #expect(at(0.2, nil) == nil, "shorter than 300 ms never shows")
        #expect(at(1, one) == nil)
        #expect(at(1.31, one) == one)
        #expect(at(1.4, nil) == one, "stays for a second")
        #expect(at(2.2, nil) == one)
        #expect(at(2.4, nil) == nil)
    }

    @Test func drivesWithOneNameSayTheirServer() {
        let drives = ["a", "b"].map { DriveRef(server: $0, id: $0, name: "Notes", url: url) }
        #expect(DriveRef.titles(drives) == ["Notes (a)", "Notes (b)"])
    }
}

@Suite struct TellingTests {
    private let start = Date(timeIntervalSince1970: 0)
    private func need(_ key: String, _ kind: Need.Kind = .hold) -> Need { Need(kind, key, .message(""), keys: [key]) }

    @Test func groupsWhatComesCloseAndTellsOnce() {
        var telling = Telling()
        telling.heard([need("a")], now: start)
        #expect(telling.due(now: start + 4.9) == nil)
        telling.heard([need("a"), need("b", .conflict), need("s", .signedOut), need("t", .trouble)], now: start + 3)
        #expect(telling.due(now: start + 5)?.map(\.text) == ["a", "b"])
        telling.heard([need("a"), need("b")], now: start + 60)
        #expect(telling.due(now: start + 100) == nil)
        telling.heard([need("c", .refused)], now: start + 100)
        #expect(telling.due(now: start + 105)?.map(\.text) == ["c"])
    }

    @Test func whatWentAwayIsNotTold() {
        var telling = Telling()
        telling.heard([need("a")], now: start)
        telling.heard([], now: start + 1)
        #expect(telling.due(now: start + 10) == nil)
    }
}
