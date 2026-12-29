import Foundation
import Testing
@testable import BonitoKit

@Suite struct StartupTests {
    @Test(arguments: [
        ("bind: address already in use", "port"),
        ("no space left on device", "space"),
        ("permission denied", "permission"),
        ("unknown", "server.log"),
    ])
    func startupOffersAFixWithoutShowingTheLog(detail: String, expected: String) {
        let output = """
          bonito serve: \(detail) bon_private
          https://private/join#private
        bonito up: The server stopped while starting. The lines above are the end of /private/server.log.
        """
        let message = Engine.message(stderr: Data(output.utf8), status: 1)
        #expect(message.contains(expected))
        #expect(!message.contains("private"))
        #expect(!message.contains("lines above"))
    }

    @Test func damagedSettingsOnFirstLaunchStillReachTheApp() async throws {
        let engine = try fake(#"""
        [ "$1" = app ] && [ "$2" = "--data=$BONITO_HOME/server" ] || exit 1
        echo '{"error":"/private/config.json is damaged. Fix it."}'
        cat >/dev/null
        """#)
        let (events, sender) = AsyncStream<Helper.Event>.makeStream()
        let helper = Helper(binary: engine.binary, environment: engine.environment) { sender.yield($0) }
        helper.start()
        defer { helper.stop() }
        var stream = events.makeAsyncIterator()
        guard case .reply(let reply) = await stream.next() else {
            Issue.record("The helper stopped without explaining the damaged settings.")
            return
        }
        let message = try #require(Engine.settingsMessage(reply.error ?? ""))
        #expect(!message.contains("private"))
        #expect(message.contains("Restore config.json"))
    }

    @Test func timeoutAndDamagedSettingsArePrivate() {
        let reason = "The server did not answer in time, so it was stopped."
        let timeout = Engine.message(stderr: Data("bonito up: \(reason) The lines above are the end of /private/server.log.".utf8), status: 1)
        #expect(timeout.contains("time"))
        #expect(!timeout.contains("private"))
        let damaged = Engine.message(stderr: Data("bonito up: /private/config.json is damaged. Fix it, or move it somewhere else.".utf8), status: 1)
        #expect(damaged.contains("config.json"))
        #expect(!damaged.contains("private"))
    }
}
