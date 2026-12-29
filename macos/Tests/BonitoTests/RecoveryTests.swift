import Foundation
import Testing
@testable import BonitoKit

@MainActor private final class Damaged: Quitter {
    var questions: [Question] = []
    var attempts: [Bool] = []
    var stopped = false
    func halt() async -> (folders: [String], server: Bool) { (["/drive"], true) }
    func unmount(_ folder: String, force: Bool) async throws -> Int {
        attempts.append(force)
        throw EngineError.failed("Cannot verify the mount.")
    }
    func ask(_ question: Question) async -> Int {
        questions.append(question)
        return question.buttons.count - 1
    }
    func down() async throws { stopped = true }
    func blocker(_ folder: String) async -> String? { nil }
    func remember(quitStops: Bool) {}
}

@MainActor @Suite struct RecoveryTests {
    @Test func failedForceIsReportedAndTheServerIsStillStopped() async {
        let app = Damaged()
        #expect(await Quitting().run(app))
        #expect(app.attempts == [false, true])
        #expect(app.questions.last?.title == "The folder may still be in Finder.")
        #expect(app.stopped)
    }
}
