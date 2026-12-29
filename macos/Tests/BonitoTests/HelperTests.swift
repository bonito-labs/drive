import Foundation
import Testing
@testable import BonitoKit

private final class Heard: @unchecked Sendable {
    private let lock = NSLock()
    private var events: [String] = []
    func add(_ event: Helper.Event) {
        lock.withLock {
            switch event {
            case .died: events.append("died")
            case .lost(let id): events.append("lost \(id)")
            case .reply(let reply): events.append(reply.error ?? "status \(reply.status?.version ?? "?")")
            }
        }
    }
    var all: [String] { lock.withLock { events } }
    func wait(_ seconds: Double = 8, until done: @escaping ([String]) -> Bool) async throws {
        let end = Date() + seconds
        while !done(all) && Date() < end { try await Task.sleep(for: .milliseconds(20)) }
    }
}

private func helper(_ script: String, _ heard: Heard) throws -> (Helper, URL) {
    let engine = try fake(script)
    let helper = Helper(binary: engine.binary, environment: engine.environment, pause: 0.05) { heard.add($0) }
    return (helper, URL(filePath: engine.environment["HOME"]!))
}

private let status = #"{"status":{"version":"7","servers":[],"mounts":[]}}"#

@Suite struct HelperTests {
    @Test func startsAgainAfterItDies() async throws {
        let heard = Heard()
        let (helper, _) = try helper("echo '\(status)'", heard)
        helper.start()
        try await heard.wait { $0.filter { $0 == "status 7" }.count >= 3 }
        helper.stop()
        #expect(heard.all.filter { $0 == "status 7" }.count >= 3)
        #expect(heard.all.contains("died"))
    }

    @Test func filesThatComeWhileItDoesNotRunAreNotForgotten() async throws {
        let heard = Heard()
        let (helper, _) = try helper("exec sleep 20", heard)
        helper.add(id: 4, drive: "s/d", paths: ["/a"])
        try await heard.wait { !$0.isEmpty }
        #expect(heard.all == ["lost 4"])
    }

    @Test func thePauseGrowsToHalfAMinute() {
        var pauses = [0.5]
        for _ in 0..<8 { pauses.append(Helper.pause(after: pauses.last!)) }
        #expect(pauses == [0.5, 1, 2, 4, 8, 16, 30, 30, 30])
    }

    @Test func halfALineWaitsForTheRest() async throws {
        let heard = Heard()
        let (helper, _) = try helper(#"printf '{"error":"ha'; sleep 0.3; printf 'lf"}\n{"error":"cut'; exec sleep 20"#, heard)
        helper.start()
        try await heard.wait { !$0.isEmpty }
        try await Task.sleep(for: .milliseconds(200))
        helper.stop()
        #expect(heard.all.filter { $0 != "died" } == ["half"])
    }

    @Test func aLineOfFiveMegabytesIsDroppedAndTheNextOneRead() async throws {
        let heard = Heard()
        let (helper, _) = try helper(#"printf '{"error":"'; head -c 5242880 /dev/zero | tr '\0' a; printf '"}\n{"error":"next"}\n'; exec sleep 20"#, heard)
        helper.start()
        try await heard.wait { !$0.isEmpty }
        helper.stop()
        #expect(heard.all.first == "next")
    }

    @Test func linesAreCutWhereverTheyBreak() {
        var lines = LineSplitter(limit: 5)
        #expect(lines.add(Data("ab".utf8)).isEmpty)
        #expect(lines.add(Data("c\nde\nlongl".utf8)).map { String(decoding: $0, as: UTF8.self) } == ["abc", "de"])
        #expect(lines.add(Data("ong\nfg\n123456\nh\n".utf8)).map { String(decoding: $0, as: UTF8.self) } == ["fg", "h"])
    }

    @Test func requestsAreLinesAndStoppingClosesItsInput() async throws {
        let heard = Heard()
        let (helper, home) = try helper(#"cat >"$HOME/in"; echo closed >"$HOME/end""#, heard)
        helper.start()
        _ = helper.pid
        helper.refresh()
        helper.add(id: 3, drive: "s/d", paths: ["/a b", "/c\"\n"])
        try await Task.sleep(for: .milliseconds(300))
        helper.stop()
        let end = Date() + 5
        while !FileManager.default.fileExists(atPath: home.appending(path: "end").path) && Date() < end { try await Task.sleep(for: .milliseconds(20)) }
        let lines = try String(contentsOf: home.appending(path: "in"), encoding: .utf8).split(separator: "\n")
        #expect(lines.count == 2)
        #expect(lines.first == #"{"refresh":true}"#)
        let add = try #require(try JSONSerialization.jsonObject(with: Data(lines.last!.utf8)) as? [String: Any])
        #expect(add["id"] as? Int == 3 && add["drive"] as? String == "s/d" && add["add"] as? [String] == ["/a b", "/c\"\n"])
        try await Task.sleep(for: .milliseconds(300))
        #expect(heard.all.isEmpty, "a helper that was stopped is not started again")
    }

    @Test func readsWhatTheBinaryWrites() throws {
        let line = #"{"status":{"version":"0.1.0","running":{"url":"http://127.0.0.1:1","version":"0.1.0","shared":false},"default":"mac/Notes","servers":[{"name":"mac","url":"http://127.0.0.1:1","local":true,"drives":[{"id":"d1","name":"Notes","write":true,"holds":[{"id":"h","actor":{"label":"Helper","type":"agent"},"files":60,"paths":["a"],"commits":1,"created":"2026-12-25T00:00:00Z"}]}]}],"mounts":[{"server":"mac","drive":"Notes","drive_id":"d1","folder":"/f","on":true,"unsent":1,"status":{"drive":"Notes","state":"connected","since":"2026-12-25T00:00:00Z","unsent":1,"unsent_bytes":3,"unsent_paths":["a.md"],"files":0,"seq":0,"cached":0}}]}}"#
        let reply = try JSONDecoder().decode(AppReply.self, from: Data(line.utf8))
        let status = try #require(reply.status)
        #expect(status.servers[0].drives[0].holds?[0].files == 60)
        #expect(status.mounts[0].status?.unsent_paths == ["a.md"])
    }
}
