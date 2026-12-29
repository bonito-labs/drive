import Foundation
import Testing
@testable import BonitoKit

@MainActor
private final class App: Quitter {
    var did: [String] = []
    var answers: [Int] = []
    var folders = ["/a", "/b"]
    var busy = 0
    var left = 0
    var program: String? = "Preview"
    var gone = false

    func ask(_ question: Question) async -> Int {
        did.append("ask \(question.title) \(question.buttons.joined(separator: "|"))")
        return answers.isEmpty ? 0 : answers.removeFirst()
    }
    func halt() async -> (folders: [String], server: Bool) {
        did.append("halt")
        return (folders, true)
    }
    func unmount(_ folder: String, force: Bool) async throws -> Int {
        did.append("unmount \(folder)\(force ? " force" : "")")
        if gone { throw EngineError.failed("\(folder) is not mounted. Run bonito status to see what is.") }
        if busy > 0 && !force {
            busy -= 1
            throw EngineError.failed("\(folder) did not unmount: A program is still using the folder. Close it.")
        }
        return left
    }
    func down() async throws { did.append("down") }
    func blocker(_ folder: String) async -> String? { program }
    func remember(quitStops: Bool) { did.append("remember \(quitStops)") }
}

@MainActor @Suite struct QuittingTests {
    @Test func unmountsEveryFolderThenStops() async {
        let app = App()
        #expect(await Quitting().run(app))
        #expect(app.did == ["halt", "unmount /a", "unmount /b", "down"])
    }

    @Test func asksAboutUploadsAndStays() async {
        let app = App()
        var plan = Quitting()
        plan.uploading = 2
        #expect(await !plan.run(app))
        #expect(app.did == ["ask 2 files are still uploading. Keep Uploading|Quit Anyway"])
    }

    @Test func saysWhatWasNotSent() async {
        let app = App()
        app.left = 3
        app.folders = ["/a"]
        #expect(await Quitting().run(app))
        #expect(app.did == ["halt", "unmount /a", "ask 3 changes were not sent. They are safe on this Mac and go out the next time you open Bonito Drive. OK", "down"])
    }

    @Test func whatIsLeftWhileSignedOutWaitsForASignIn() async {
        let app = App()
        app.left = 1
        app.folders = ["/a"]
        var plan = Quitting()
        plan.signedOut = true
        #expect(await plan.run(app))
        #expect(app.did.contains("ask 1 change was not sent. It is safe on this Mac and goes out after you sign in again. OK"))
    }

    @Test func aFolderThatIsGoneIsNoQuestion() async {
        let app = App()
        app.gone = true
        #expect(await Quitting().run(app))
        #expect(app.did == ["halt", "unmount /a", "unmount /b", "down"])
    }

    @Test func aBusyFolderIsTriedAgainOrForced() async {
        let app = App()
        app.folders = ["/a"]
        app.busy = 2
        app.answers = [0, 1]
        #expect(await Quitting().run(app))
        let asked = "ask Preview still uses your drive Try Again|Quit Anyway"
        #expect(app.did == ["halt", "unmount /a", asked, "unmount /a", asked, "unmount /a force", "down"])
        let unknown = App()
        unknown.program = nil
        unknown.busy = 1
        _ = await Quitting().run(unknown)
        #expect(unknown.did.contains("ask A program still uses your drive Try Again|Quit Anyway"))
    }

    @Test(arguments: [(0, true, ["remember false"]), (1, true, ["remember true", "halt", "unmount /a", "unmount /b", "down"]), (2, false, [])])
    func othersUseIt(answer: Int, goes: Bool, then: [String]) async {
        let app = App()
        app.answers = [answer]
        var plan = Quitting()
        plan.shared = true
        #expect(await plan.run(app) == goes)
        #expect(Array(app.did.dropFirst()) == then)
    }

    @Test func theAnswerAboutOthersIsKept() async {
        let app = App()
        var plan = Quitting()
        plan.shared = true
        plan.quitStops = false
        #expect(await plan.run(app))
        #expect(app.did.isEmpty)
    }

    @Test func loggingOutAsksNothing() async {
        let app = App()
        app.busy = 1
        app.left = 2
        var plan = Quitting()
        plan.leaving = true
        plan.uploading = 2
        plan.shared = true
        plan.quitStops = false
        #expect(await plan.run(app))
        #expect(app.did == ["halt", "unmount /a", "unmount /b", "down"])
    }
}
