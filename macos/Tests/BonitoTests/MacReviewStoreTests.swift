import AppKit
import Foundation
import Testing
@testable import Bonito
@testable import BonitoKit

@Suite struct MacReviewStoreTests {
    private let start = Date(timeIntervalSince1970: 1_000_000)

    private func folder() throws -> URL {
        let folder = FileManager.default.temporaryDirectory.appending(path: "reviews-\(UUID().uuidString)", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        return folder
    }

    private func status(_ pairs: [[String: Any]]?) throws -> AppStatus { try MacHandoffTests.status(pairs) }

    private func needs(_ status: AppStatus, _ reviews: RenameReviews) -> [Need] {
        Shown.of(status, Activity(), saving: Unsent.of(status), reviews: reviews).needs
    }

    private func relaunched(_ reviews: RenameReviews, in folder: URL) throws -> RenameReviews {
        try reviews.save(folder)
        return RenameReviews.load(folder)
    }

    @Test func survivesReopeningBeforeTheDriveIsBackInFinder() throws {
        let folder = try folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        var reviews = RenameReviews()
        let notice = try status([MacHandoffTests.contract])
        reviews.update(notice, now: start)
        let before = needs(notice, reviews)
        var later = try relaunched(reviews, in: folder)
        #expect(later == reviews)
        var unmounted = try status(nil)
        unmounted.mounts[0].on = false
        later.update(unmounted, now: start + 10)
        #expect(needs(unmounted, later) == before)
        let clean = try status(nil)
        later.update(clean, now: start + 20)
        #expect(needs(clean, later) == before)
        let permissions = try FileManager.default.attributesOfItem(atPath: folder.appending(path: "reviews.json").path)[.posixPermissions] as? Int
        #expect(permissions == 0o600)
    }

    @Test func dismissalLastsAndARecurrenceAlertsAgain() throws {
        let folder = try folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        let file = folder.appending(path: "order.txt")
        try Data("kept".utf8).write(to: file)
        var reviews = RenameReviews(), telling = Telling()
        let notice = try status([MacHandoffTests.contract]), clean = try status(nil)
        reviews.update(notice, now: start)
        let first = try #require(needs(notice, reviews).first?.reviewID)
        try post(["moved_rev": 8, "rev": 9], to: &reviews)
        #expect(needs(notice, reviews).isEmpty)
        var later = try relaunched(reviews, in: folder)
        later.update(notice, now: start + 5)
        #expect(needs(notice, later).isEmpty)
        later.update(clean, now: start + 70)
        later = try relaunched(later, in: folder)
        #expect(!FileManager.default.fileExists(atPath: folder.appending(path: "reviews.json").path))
        later.update(notice, now: start + 120)
        let again = needs(notice, later)
        #expect(again.count == 1 && again.first?.reviewID != first)
        telling.heard(again, now: start + 120)
        #expect(telling.due(now: start + 125) == again)
        #expect(try Data(contentsOf: file) == Data("kept".utf8))
    }

    @Test func theSameFilesStayOneAlertThroughAnotherRenameAndWhenIDsArrive() throws {
        var reviews = RenameReviews()
        var bare = MacHandoffTests.contract
        (bare["id"], bare["moved_id"]) = (nil, nil)
        var renamed = MacHandoffTests.contract
        renamed["moved"] = "final.txt"
        for (time, pair) in [bare, MacHandoffTests.contract, renamed].enumerated() {
            let notice = try status([pair])
            reviews.update(notice, now: start + Double(time))
            #expect(needs(notice, reviews).count == 1)
        }
        let clean = try status(nil)
        #expect(needs(clean, reviews).map(\.text) == ["order.txt and final.txt were saved separately"])
    }

    @Test func pathsAreKeptByteForByte() throws {
        let folder = try folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        var reviews = RenameReviews()
        let pairs: [[String: Any]] = [["path": "caf\u{e9} #1?.txt", "moved": "a%20b"], ["path": "cafe\u{301} #1?.txt", "moved": "a%20b"]]
        let notice = try status(pairs)
        reviews.update(notice, now: start)
        var later = try relaunched(reviews, in: folder)
        later.update(notice, now: start + 1)
        #expect(needs(notice, later) == needs(notice, reviews))
        #expect(needs(notice, later).count == 2)
    }

    @Test(arguments: ["", "{", "{}", "[{\"server\":1}]", "not json"])
    func aDamagedFileMeansNothingToReview(contents: String) throws {
        let folder = try folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        #expect(RenameReviews.load(folder) == RenameReviews())
        try Data(contents.utf8).write(to: folder.appending(path: "reviews.json"))
        #expect(RenameReviews.load(folder) == RenameReviews())
    }

    @Test func expiresADayAfterTheLastReportAlsoAcrossReopening() throws {
        let folder = try folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        var reviews = RenameReviews()
        reviews.update(try status([MacHandoffTests.contract]), now: start)
        var later = try relaunched(reviews, in: folder)
        later.expire(now: start + 86399)
        #expect(later != RenameReviews())
        later.expire(now: start + 86400)
        #expect(later == RenameReviews())
    }

    @Test func signOutRemovesTheSavedReview() throws {
        let folder = try folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        var reviews = RenameReviews()
        reviews.update(try status([MacHandoffTests.contract]), now: start)
        try reviews.save(folder)
        var ended = try status(nil)
        ended.mounts[0].status?.state = "signed_out"
        reviews.update(ended, now: start + 1)
        try reviews.save(folder)
        #expect(!FileManager.default.fileExists(atPath: folder.appending(path: "reviews.json").path))
    }

    private let studio = URL(string: "https://studio.invalid")!

    @Test func thePageCanSayThatBothFilesWereKept() throws {
        let origin = try #require(Origin(studio))
        let pair: [String: Any] = ["drive": "d_print", "moved_id": "f_original", "id": "f_new", "moved_rev": 8, "rev": 9]
        let body = ["reviewed": pair]
        func message(_ body: Any, main: Bool = true, host: String = "studio.invalid") -> PageMessage? {
            PageMessage(body, mainFrame: main, from: ("https", host, 443), origin: origin)
        }
        #expect(message(body) == .reviewed(.init(drive: "d_print", movedID: "f_original", id: "f_new", movedRev: 8, rev: 9)))
        #expect(message(body, main: false) == nil)
        #expect(message(body, host: "other.invalid") == nil)
        #expect(message(["reviewed": pair.merging(["extra": true]) { $1 }]) == nil)
        #expect(message(["reviewed": ["drive": "d_print", "id": "f_new"]]) == nil)
        #expect(message(["reviewed": true]) == nil)
    }

    /// The page's message goes through the same parser as in the window.
    private func post(_ fields: [String: Any], to reviews: inout RenameReviews, server: String = "studio", address: URL? = nil) throws {
        let origin = try #require(Origin(studio))
        let pair = ["drive": "d_print", "moved_id": "f_original", "id": "f_new"].merging(fields) { $1 }
        guard case .reviewed(let answer)? = PageMessage(["reviewed": pair], mainFrame: true,
                                                       from: ("https", "studio.invalid", 443), origin: origin) else { return }
        reviews.acknowledge(answer, server: server, at: address ?? studio)
    }

    @Test func anAnswerAppliesOnlyToTheSameServerDriveAndOrderedPair() throws {
        var reviews = RenameReviews()
        let notice = try status([MacHandoffTests.contract])
        reviews.update(notice, now: start)
        let fields: [String: Any] = ["moved_rev": 8, "rev": 9]
        try post(fields, to: &reviews, server: "other")
        try post(fields, to: &reviews, address: URL(string: "https://other.invalid")!)
        try post(fields.merging(["drive": "d_other"]) { $1 }, to: &reviews)
        try post(fields.merging(["moved_id": "f_new", "id": "f_original"]) { $1 }, to: &reviews)
        #expect(needs(notice, reviews).count == 1)
        try post(fields, to: &reviews)
        #expect(needs(notice, reviews).isEmpty)
    }

    @Test(arguments: ["moved_rev", "rev"], [true, false])
    func anOldReviewDoesNotDismissANewerRevision(side: String, stillReported: Bool) throws {
        let folder = try folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        var reviews = RenameReviews()
        reviews.update(try status([MacHandoffTests.contract]), now: start)
        var newer = MacHandoffTests.contract
        newer[side] = 10
        let notice = try status([newer]), now = stillReported ? notice : try status(nil)
        reviews.update(notice, now: start + 1)
        reviews.update(now, now: start + 2)
        reviews = try relaunched(reviews, in: folder)
        let before = needs(now, reviews)
        try #require(before.count == 1)
        try post(["moved_rev": 8, "rev": 9], to: &reviews)
        #expect(needs(now, reviews) == before)
        try post(["moved_rev": 8, "rev": 9].merging([side: 10]) { $1 }, to: &reviews)
        #expect(needs(now, reviews).isEmpty)
        reviews.update(now, now: start + 3)
        #expect(needs(now, reviews).isEmpty)
    }

    @Test(arguments: [["moved_rev": 8, "rev": 9], ["moved_rev": 12, "rev": 11]])
    func aReviewOfWhatTheMacKnowsOrLaterDismisses(revisions: [String: Int]) throws {
        let notice = try status([MacHandoffTests.contract])
        var reviews = RenameReviews()
        reviews.update(notice, now: start)
        try post(revisions, to: &reviews)
        #expect(needs(notice, reviews).isEmpty)
    }

    @Test(arguments: [["moved_rev": 8], ["rev": 9], [:]] as [[String: Int]])
    func anIncompleteAnswerCannotDismissAReview(revisions: [String: Int]) throws {
        var reviews = RenameReviews()
        let notice = try status([MacHandoffTests.contract])
        reviews.update(notice, now: start)
        try post(revisions, to: &reviews)
        #expect(needs(notice, reviews).count == 1)
    }

    @Test(arguments: ["moved_rev", "rev"], [true, false])
    func aLaggingMountCannotEraseANewerRevision(side: String, newerFirst: Bool) throws {
        var reviews = RenameReviews()
        var restored = MacHandoffTests.contract
        restored[side] = 11
        let stale = try status([MacHandoffTests.contract])
        var both = try status([restored])
        var other = stale.mounts[0]
        other.folder = "/second"
        both.mounts.insert(other, at: newerFirst ? 1 : 0)
        reviews.update(both, now: start)
        // This is also the page's answer for a deleted file at drive revision 10.
        try post(["moved_rev": 10, "rev": 10], to: &reviews)
        #expect(needs(both, reviews).count == 1)
        reviews.update(stale, now: start + 1)
        try post(["moved_rev": 10, "rev": 10], to: &reviews)
        #expect(needs(stale, reviews).count == 1)
        try post(["moved_rev": 10, "rev": 10].merging([side: 11]) { $1 }, to: &reviews)
        #expect(needs(stale, reviews).isEmpty)
    }

    @Test func aRemovedServerOrRevokedDriveCannotLeaveAReview() throws {
        let notice = try status([MacHandoffTests.contract])
        var removed = notice
        removed.servers = []
        var revoked = notice
        revoked.mounts = []
        revoked.servers[0].drives = []
        for ended in [removed, revoked] {
            var reviews = RenameReviews()
            reviews.update(notice, now: start)
            reviews.update(ended, now: start + 1)
            #expect(needs(ended, reviews).isEmpty)
        }
    }

    @Test func aReviewSavedWithoutRevisionsCanStillBeDismissed() throws {
        let folder = try folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        var old = MacHandoffTests.contract
        (old["rev"], old["moved_rev"]) = (nil, nil)
        let notice = try status([old])
        var reviews = RenameReviews()
        reviews.update(notice, now: start)
        try reviews.save(folder)
        let saved = try String(contentsOf: folder.appending(path: "reviews.json"), encoding: .utf8)
        #expect(!saved.lowercased().contains("rev\""))
        reviews = RenameReviews.load(folder)
        #expect(needs(notice, reviews).count == 1)
        try post(["moved_rev": 8, "rev": 9], to: &reviews)
        #expect(needs(notice, reviews).isEmpty)
    }

    @Test(arguments: [true, 1.5, -1, "9", Double.nan, 9_007_199_254_740_992] as [any Sendable])
    func aRevisionThatIsNotAWholeNumberIsRefused(value: any Sendable) throws {
        let notice = try status([MacHandoffTests.contract])
        var reviews = RenameReviews()
        reviews.update(notice, now: start)
        try post(["moved_rev": 8, "rev": value], to: &reviews)
        #expect(needs(notice, reviews).count == 1)
    }

    @MainActor @Test func theWindowOpensThePairAtItsRoute() {
        let (page, route) = ConsoleWindow.destination("needs/d_print/separate/f_original/f_new", at: URL(string: "http://127.0.0.1")!)
        #expect(route == "/needs/d_print/separate/f_original/f_new")
        #expect(page.query == nil)
    }
}
