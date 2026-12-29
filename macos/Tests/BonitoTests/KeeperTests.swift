import Foundation
import Testing
@testable import BonitoKit

private typealias Mount = AppStatus.Mount
private let url = "http://127.0.0.1:1"
private let start = Date(timeIntervalSince1970: 1000)

private func drive(_ id: String) -> AppStatus.Drive { .init(id: id, name: id.uppercased()) }
private func server(_ drives: [String], error: String? = nil) -> AppStatus.Server {
    .init(name: "mac", url: url, local: true, code: error == nil ? nil : "unavailable", error: error, drives: drives.map(drive))
}
private func mount(_ id: String, on: Bool = true, stopped: Bool = false) -> Mount {
    .init(server: "mac", drive: id.uppercased(), id: id, folder: "/b/\(id)", on: on, stopped: stopped)
}
private func status(_ servers: [AppStatus.Server], _ mounts: [Mount] = [], running: String? = "1") -> AppStatus {
    AppStatus(version: "1", running: running.map { .init(url: url, version: $0) }, default: "mac/B", servers: servers, mounts: mounts)
}
private func ref(_ id: String, folder: String? = nil) -> DriveRef { DriveRef(server: "mac", id: id, name: id.uppercased(), url: url, folder: folder) }

private func next(_ keeper: inout Keeper, _ status: AppStatus, hidden: Set<String> = [], hasServer: Bool = true, at seconds: Double = 0) -> Keeper.Action? {
    var settings = Settings()
    settings.hidden = hidden
    return keeper.next(status, settings, hasServer: hasServer, now: start + seconds)
}

@Suite struct KeeperTests {
    @Test func mountsTheDefaultFirstAndOneAtATime() {
        var keeper = Keeper()
        let two = status([server(["a", "b"])])
        #expect(next(&keeper, two) == .mount(ref("b")))
        #expect(next(&keeper, two) == nil)
        keeper.finished(.mount(ref("b")), failed: nil, now: start)
        #expect(next(&keeper, two) == .mount(ref("a")))
    }

    @Test func waitsForTheStatusAfterASetupOfThePersons() {
        var keeper = Keeper()
        keeper.busy = true
        keeper.acted(now: start)
        // The status from before the setup mounted the drive.
        let stale = status([server(["a"])])
        #expect(next(&keeper, stale, at: 0.25) == nil, "the setup has just mounted it")
        #expect(next(&keeper, stale, at: 3) == .mount(ref("a")))
    }

    @Test func leavesAloneWhatIsHiddenOrThere() {
        var keeper = Keeper()
        #expect(next(&keeper, status([server(["a"])]), hidden: ["mac/a"]) == nil)
        #expect(next(&keeper, status([server(["a"])], [mount("a")])) == nil)
        #expect(next(&keeper, status([server(["a"])], [mount("a")]), hidden: ["mac/a"]) == .unmount(folder: "/b/a"))
    }

    @Test func takesAwayTheFolderOfADriveThatIsGone() {
        var keeper = Keeper()
        var gone = mount("a")
        gone.status = .init(state: "closed")
        gone.unsent = 1
        #expect(next(&keeper, status([server([])], [gone])) == nil, "a change in it was not sent")
        gone.unsent = 0
        #expect(next(&keeper, status([server([])], [gone])) == .unmount(folder: "/b/a"))
        var other = Keeper()
        #expect(next(&other, status([server([])], [mount("a", on: false, stopped: true)])) == nil, "it cannot come back")
    }

    @Test func startsTheServerOfThisMacOnlyWhenItHasOne() {
        var keeper = Keeper()
        let down = status([server([], error: "refused")], running: nil)
        #expect(next(&keeper, down, hasServer: false) == nil)
        #expect(next(&keeper, status([server(["a"])], [mount("a")], running: nil)) == nil, "something else answers there")
        #expect(next(&keeper, down) == .up)
    }

    @Test func mountsAgainWhatStopped() {
        var keeper = Keeper()
        #expect(next(&keeper, status([server(["a"])], [mount("a", on: false, stopped: true)])) == .mount(ref("a")))
        var offline = Keeper()
        #expect(next(&offline, status([server([], error: "no route")], [mount("a", on: false, stopped: true)], running: "1")) == .mount(ref("a")))
    }

    @Test func noMoreThanEight() {
        var keeper = Keeper()
        let ids = (0..<10).map { "d\($0)" }
        #expect(next(&keeper, status([server(ids)], ids.prefix(8).map { mount($0) })) == nil)
        #expect(next(&keeper, status([server(ids)], ids.prefix(7).map { mount($0) })) != nil)
    }

    @Test func failuresWaitLongerAndShowAfterTheSecond() {
        var keeper = Keeper()
        let one = status([server(["a"])])
        var now = 0.0
        for (failure, pause) in [2.0, 5, 15, 60, 60].enumerated() {
            #expect(next(&keeper, one, at: now) == .mount(ref("a")))
            keeper.finished(.mount(ref("a")), failed: "no", now: start + now)
            #expect(keeper.troubles == (failure > 0 ? ["no"] : []))
            #expect(next(&keeper, one, at: now + pause - 0.1) == nil)
            now += pause
        }
        #expect(next(&keeper, status([server(["a"])], [mount("a")]), at: now) == nil)
        #expect(keeper.troubles.isEmpty)
    }

    @Test func givesTheStatusTimeToShowWhatWasDone() {
        var keeper = Keeper()
        let one = status([server(["a"])])
        #expect(next(&keeper, one) == .mount(ref("a")))
        keeper.finished(.mount(ref("a")), failed: nil, now: start)
        #expect(next(&keeper, one, at: 1) == nil)
        #expect(next(&keeper, one, at: 4) == .mount(ref("a")))
    }

    @Test(arguments: [("1.2.0", "1.1.9", true), ("2", "1.9", true), ("1.0", "1", false), ("1.0.1", "1", true), ("1", "2", false), ("1.2-dev", "1.1", false), ("2", "dev", false), ("", "1", false)])
    func versions(a: String, b: String, newer: Bool) {
        #expect(Keeper.newer(a, than: b) == newer)
    }

    @Test func updatesAnOlderServerOnce() {
        var keeper = Keeper()
        let old = status([server(["a"])], [mount("a")], running: "0.9")
        #expect(next(&keeper, old) == .update(folders: ["/b/a"]))
        keeper.finished(.update(folders: ["/b/a"]), failed: "no", now: start)
        #expect(next(&keeper, old, at: 100) == nil)
    }

    @Test func neverWhileQuitting() {
        var keeper = Keeper()
        keeper.quitting = true
        #expect(next(&keeper, status([server(["a"])], running: "0.1")) == nil)
    }
}
