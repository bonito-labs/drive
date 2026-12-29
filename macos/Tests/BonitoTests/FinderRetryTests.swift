import Foundation
import Testing
@testable import BonitoKit

@Suite struct FinderRetryTests {
    private let start = Date(timeIntervalSince1970: 1000)
    private let url = "http://127.0.0.1:1"

    @Test(arguments: [false, true])
    func retryingAFinderChoiceAfterCancellingIt(mounted: Bool) {
        let drive = DriveRef(server: "mac", id: "notes", name: "Notes", url: url)
        let notes = AppStatus.Mount(server: "mac", drive: "Notes", id: "notes", folder: "/b/Notes")
        let other = AppStatus.Mount(server: "mac", drive: "Other", id: "other", folder: "/b/Other")
        let status = AppStatus(servers: [.init(name: "mac", url: url, drives: [
            .init(id: "notes", name: "Notes"), .init(id: "other", name: "Other")
        ])], mounts: mounted ? [notes, other] : [other])
        let action: Keeper.Action = mounted ? .unmount(folder: notes.folder) : .mount(drive)
        var settings = Settings()
        if mounted { settings.hidden.insert(drive.key) }
        var keeper = Keeper()
        func next(_ seconds: TimeInterval) -> Keeper.Action? {
            keeper.next(status, settings, hasServer: false, now: start + seconds)
        }
        func toggleFinder(at seconds: TimeInterval) -> Keeper.Action? {
            settings.hidden.formSymmetricDifference([drive.key])
            return next(seconds)
        }

        for seconds in [0.0, 2, 7, 22] {
            #expect(next(seconds) == action)
            keeper.finished(action, failed: "Busy", now: start + seconds)
        }
        #expect(keeper.troubles == ["Busy"])
        #expect(next(23) == nil, "automatic retries must still wait a minute")

        #expect(toggleFinder(at: 24) == nil)
        #expect(keeper.troubles.isEmpty)
        #expect(toggleFinder(at: 25) == action, "a fresh choice in the menu should try again now")

        // The person can also change their mind before the command finishes.
        #expect(toggleFinder(at: 25.25) == nil)
        keeper.finished(action, failed: "Busy", now: start + 25.5)
        #expect(next(25.75) == nil)
        #expect(toggleFinder(at: 26) == action)

        keeper.finished(action, failed: "Busy", now: start + 26)
        #expect(keeper.troubles.isEmpty)
        #expect(next(27) == nil)
        #expect(next(28) == action)
        keeper.finished(action, failed: nil, now: start + 28)
        #expect(toggleFinder(at: 29) == nil)
        #expect(toggleFinder(at: 30) == nil, "a successful command still needs time to show up in status")
        #expect(next(31) == action)
    }

    @Test(arguments: [false, true])
    func automaticRemovalOfAClosedFolderBacksOff(stillListed: Bool) throws {
        let folder = AppStatus.Mount(server: "mac", drive: "Notes", id: "notes", folder: "/b/Notes", status: .init(state: "closed"))
        // The server's list can still include a folder that already knows it is closed.
        let server = AppStatus.Server(name: "mac", url: url, drives: stillListed ? [.init(id: "notes", name: "Notes")] : [])
        var status = AppStatus(servers: [server], mounts: [folder])
        var keeper = Keeper()
        status.mounts[0].unsent = 1
        #expect(keeper.next(status, Settings(), hasServer: false, now: start) == nil)
        status.mounts[0].unsent = 0
        try expectRetries(status, .unmount(folder: folder.folder))
    }

    @Test func remountingAStoppedFolderWhileOfflineBacksOff() throws {
        let folder = AppStatus.Mount(server: "mac", drive: "Notes", id: "notes", folder: "/b/Notes", on: false, stopped: true)
        let server = AppStatus.Server(name: "mac", url: url, error: "Offline")
        let status = AppStatus(servers: [server], mounts: [folder])
        let drive = DriveRef(server: "mac", id: "notes", name: "Notes", url: url)
        try expectRetries(status, .mount(drive))
    }

    private func expectRetries(_ status: AppStatus, _ action: Keeper.Action) throws {
        var keeper = Keeper()
        func next(_ seconds: TimeInterval) -> Keeper.Action? {
            keeper.next(status, Settings(), hasServer: false, now: start + seconds)
        }
        for (seconds, pause) in [(0.0, 2.0), (2, 5), (7, 15)] {
            try #require(next(seconds) == action)
            keeper.finished(action, failed: "Busy", now: start + seconds)
            #expect(next(seconds + 1) == nil)
            #expect(keeper.troubles == (seconds == 0 ? [] : ["Busy"]))
            try #require(next(seconds + pause - 0.25) == nil)
        }
        #expect(next(22) == action)
    }
}
