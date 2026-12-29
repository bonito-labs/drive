import Testing
@testable import Bonito
@testable import BonitoKit

@Suite struct DropFeedbackTests {
    private let status = AppStatus(servers: [.init(name: "Home", url: "http://127.0.0.1")])

    @Test func aFailedDropCannotLookLikeACompleteUpload() {
        var doing = Activity()
        doing.dropError = "Nothing was added. The drive is full."
        let failed = Shown.of(status, doing, saving: nil)
        #expect(failed.line == "Not all files were added")
        #expect(failed.icon == .attention)
        #expect(failed.needs.map(\.page) == [.message("Nothing was added. The drive is full.")])

        doing.added = "Added notes.txt"
        doing.dropError = "1 file was not added. The drive is full."
        let partial = Shown.of(status, doing, saving: nil)
        #expect(partial.line == "Not all files were added")
        #expect(partial.needs.map(\.kind) == [.drop])
        var offline = status
        offline.servers[0].code = "unavailable"
        #expect(Shown.of(offline, doing, saving: nil).line == "Offline")
        doing.dropError = nil
        #expect(Shown.of(status, doing, saving: nil).line == "Added notes.txt")
    }

    @Test func aFailureDuringAnOpenMenuSurvivesUntilItsDetailsAreShown() {
        var feedback = DropFeedback()
        let message = "Could not add the files. The drive is full."
        let detail = Need(.drop, message, .message(message))
        feedback.error = message
        feedback.menuClosed()
        #expect(feedback.error == message)

        feedback.didList(Need(.trouble, "Check this drive", .message("Check this drive")))
        feedback.menuClosed()
        #expect(feedback.error == message)

        // A second drop may fail for exactly the same reason while the first is listed.
        feedback.didList(detail)
        feedback.error = message
        feedback.menuClosed()
        #expect(feedback.error == message)

        feedback.didList(detail)
        feedback.menuClosed()
        #expect(feedback.error == nil)
    }
}
