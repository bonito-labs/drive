import Foundation
import Testing
@testable import Bonito
@testable import BonitoKit

private let invite = "https://nas.example:7421/drive/join#abc.def"

@Suite struct StartupPolishTests {
    @Test(arguments: [
        "bonito join '\(invite)'", "  bonito join '\(invite)'\n", "bonito join \(invite)", "bonito join \"\(invite)\"",
        invite, "<\(invite)>",
    ])
    func theCommandFromAnInviteGivesItsLink(pasted: String) throws {
        #expect(try JoinLink.check(pasted) == invite)
    }

    @Test(arguments: [
        "bonito join", "bonito join ''", "bonito join --insecure '\(invite)'", "bonito join '\(invite)' --name=Sam",
        "bonito join '\(invite)' '\(invite)'", "bonito join bonito join '\(invite)'", "bonito move '\(invite)'",
        "Run bonito join '\(invite)'", "bonito join '\(invite)", "bonito join \(invite)'", "bonito join '\(invite)\"",
        "bonito join <\(invite)>", "bonito join '\(invite)';echo", "bonito join \(invite)&&echo",
        "bonito join \(invite)$(echo)", "bonito join \(invite)\nmore", "bonito join 'https://u:p@nas/join#a'",
        "bonito join 'ftp://nas/join#a'", "bonito join 'https:///join#a'", "bonito join 'https://nas/device#a'",
        "bonito join 'https://nas/join#'",
    ])
    func anythingElseAroundALinkIsRefused(pasted: String) {
        #expect(throws: JoinLink.Invalid.self) { try JoinLink.check(pasted) }
    }

    @MainActor @Test func setupPassesOnlyTheLinkAndRejectsExtraCommands() {
        let setup = SetupModel()
        var joined: [String] = []
        setup.join = { link, _ in joined.append(link) }
        setup.link = "bonito join '\(invite)'"
        setup.submitJoin()
        #expect(joined == [invite])
        #expect(setup.error == nil)

        setup.link = "bonito join '\(invite)' | more"
        setup.submitJoin()
        #expect(joined == [invite])
        #expect(setup.error != nil)
        #expect(setup.error?.contains(invite) == false)
    }
}
