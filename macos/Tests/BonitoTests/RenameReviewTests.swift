import Foundation
import Testing
@testable import BonitoKit

@Suite struct RenameReviewTests {
    private typealias Pair = AppStatus.Mount.State.ReusedName
    private let pair = Pair(path: "docs/draft.md", moved: "archive/draft.md")
    private let start = Date(timeIntervalSince1970: 0)
    private let saved = Shown(icon: .normal, line: "Everything is saved")

    private func status(_ pairs: [Pair]? = nil, drive: String = "d", folder: String = "/notes") -> AppStatus {
        var state = AppStatus.Mount.State()
        state.reused = pairs
        return AppStatus(servers: [.init(name: "studio", url: "https://studio.invalid", drives: [.init(id: drive, name: "Notes")])],
                         mounts: [.init(server: "studio", drive: "Notes", id: drive, folder: folder, status: state)])
    }

    private func view(_ status: AppStatus, _ reviews: RenameReviews) -> Shown {
        Shown.of(status, Activity(), saving: Unsent.of(status), reviews: reviews)
    }

    @Test func shortReportSurvivesUntilReviewAndCanRecur() throws {
        var reviews = RenameReviews(), telling = Telling()
        let notice = status([pair]), clean = status()
        #expect(view(clean, reviews) == saved)
        reviews.update(notice, now: start + 57)
        let first = view(notice, reviews)
        let id = try #require(first.needs.first?.reviewID)
        telling.heard(first.needs, now: start + 57)
        for time in [60.0, 61, 62] {
            reviews.update(clean, now: start + time)
            #expect(view(clean, reviews) == first)
            telling.heard(view(clean, reviews).needs, now: start + time)
        }
        #expect(telling.due(now: start + 62) == first.needs)
        #expect(telling.due(now: start + 70) == nil)
        reviews.acknowledge(id)
        #expect(view(clean, reviews) == saved)
        reviews.update(notice, now: start + 120)
        reviews.acknowledge(id)
        let again = view(notice, reviews)
        let next = try #require(again.needs.first?.reviewID)
        #expect(next != id)
        telling.heard(again.needs, now: start + 120)
        #expect(telling.due(now: start + 125) == again.needs)
    }

    @Test func reviewAppliesToOnePairUntilItLeavesTheReport() throws {
        var reviews = RenameReviews()
        let other = Pair(path: "other/draft.md", moved: "other/new.md")
        let both = status([pair, other, pair])
        reviews.update(both, now: start)
        let items = view(both, reviews).needs
        try #require(items.count == 2)
        #expect(items[0].text != items[1].text)
        #expect(items[0].page != items[1].page)
        #expect(!items.flatMap(\.keys).joined().contains("draft.md"))
        let first = try #require(items[0].reviewID)
        let second = try #require(items[1].reviewID)
        reviews.acknowledge(first)
        reviews.update(both, now: start + 1)
        #expect(view(both, reviews).needs.compactMap(\.reviewID) == [second])
        reviews.update(status([]), now: start + 2)
        reviews.update(both, now: start + 3)
        reviews.acknowledge(second) // The earlier alert was still open when both returned.
        let again = view(both, reviews).needs
        #expect(again.count == 2)
        #expect(again.allSatisfy { $0.reviewID != first && $0.reviewID != second })
    }

    @Test func staysWhileItsMountIsAway() {
        let notice = status([pair])
        var off = status(), removed = status()
        off.mounts[0].on = false
        removed.mounts = []
        for away in [off, removed, status(folder: "/other")] {
            var reviews = RenameReviews()
            reviews.update(notice, now: start)
            reviews.update(away, now: start + 1)
            #expect(view(away, reviews).needs.compactMap(\.reviewID).count == 1)
        }
    }

    @Test func clearedWhenAccessOrTheDriveEnds() {
        let notice = status([pair])
        var closed = status(), otherServer = status(), signedOut = status(), refused = status(), left = status(), gone = status()
        signedOut.mounts[0].status?.state = "signed_out"
        closed.mounts[0].status?.state = "closed"
        otherServer.servers[0].url = "https://other.invalid"
        refused.servers[0].code = "unauthorized"
        left.servers = []
        gone.servers[0].drives = []
        gone.mounts[0].on = false
        for ended in [closed, otherServer, signedOut, refused, left, gone] {
            var reviews = RenameReviews()
            reviews.update(notice, now: start)
            reviews.update(ended, now: start + 1)
            reviews.update(status(), now: start + 2)
            #expect(view(status(), reviews) == saved)
        }
    }

    @Test func boundsOldReportsWithoutHidingCurrentOnes() {
        var reviews = RenameReviews()
        let many = status((0..<20).map { Pair(path: "old/\($0)", moved: "new/\($0)") })
        reviews.update(many, now: start)
        let notice = status([pair])
        reviews.update(notice, now: start + 10)
        #expect(view(notice, reviews).needs.count == 20)
        reviews.update(status(), now: start + 60)
        reviews.expire(now: start + 86400)
        let left = view(status(), reviews).needs
        #expect(left.count == 1 && left.first?.text.contains("draft.md") == true)
        reviews.expire(now: start + 86410)
        #expect(view(status(), reviews) == saved)
    }
}
