import Foundation
import Testing
@testable import BonitoKit

func temporaryFolder() throws -> URL {
    let url = FileManager.default.temporaryDirectory.appending(path: "bonito-\(UUID().uuidString)", directoryHint: .isDirectory)
    try FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
    return url
}

/// A stand-in binary with a throwaway home.
func fake(_ script: String) throws -> Engine {
    let folder = try temporaryFolder()
    let binary = folder.appending(path: "bonito")
    try "#!/bin/sh\n\(script)\n".write(to: binary, atomically: true, encoding: .utf8)
    try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: binary.path)
    return Engine(binary: binary, environment: ["HOME": folder.path, "BONITO_HOME": folder.path, "PATH": "/usr/bin:/bin"])
}

private func error(_ work: () async throws -> some Any) async -> EngineError? {
    do { _ = try await work(); return nil } catch { return error as? EngineError }
}

@Suite struct EngineTests {
    @Test func passesArgumentsWithoutAShell() async throws {
        let out = try await fake(#"printf '%s\n' "$@""#).run(["join", "a b; $(echo no)"], timeout: 5)
        #expect(String(decoding: out, as: UTF8.self) == "join\na b; $(echo no)\n")
    }

    @Test func errorIsTheLastLineWrittenForPeople() async throws {
        let engine = try fake("echo '  log line' >&2; echo 'bonito join: That link is cut off. Copy the whole link again.' >&2; exit 1")
        #expect(await error { try await engine.join(link: "x") } == .failed("That link is cut off. Copy the whole link again."))
    }

    @Test func garbageIsNotAnAnswer() async throws {
        let engine = try fake("echo 'not json'")
        #expect(await error { try await engine.up() } == .badAnswer)
    }

    @Test(arguments: ["exec sleep 30", "trap '' TERM; while :; do sleep 0.1; done"])
    func hangIsStopped(script: String) async throws {
        let engine = try fake(script)
        let began = Date()
        #expect(await error { try await engine.run([], timeout: 0.3) } == .timedOut)
        #expect(Date().timeIntervalSince(began) < 4)
    }

    @Test func hugeOutputIsStopped() async throws {
        var engine = try fake("exec yes")
        engine.limit = 100_000
        #expect(await error { try await engine.run([], timeout: 20) } == .tooMuch)
    }

    @Test func bothPipesFullDoNotDeadlock() async throws {
        let engine = try fake("head -c 600000 /dev/zero >&2; head -c 600000 /dev/zero")
        #expect(try await engine.run([], timeout: 10).count == 600_000)
    }

    @Test func aChildOfTheChildDoesNotHoldItUp() async throws {
        let began = Date()
        let out = try await fake("sleep 5 & echo done").run([], timeout: 10)
        #expect(String(decoding: out, as: UTF8.self) == "done\n")
        #expect(Date().timeIntervalSince(began) < 4)
    }

    @Test func cancellationStopsTheChild() async throws {
        let engine = try fake("exec sleep 30")
        let task = Task { try await engine.run([], timeout: 30) }
        try await Task.sleep(for: .milliseconds(200))
        let began = Date()
        task.cancel()
        await #expect(throws: CancellationError.self) { try await task.value }
        #expect(Date().timeIntervalSince(began) < 3)
    }

    @Test func unmountSaysWhatWasNotSent() async throws {
        let engine = try fake(#"echo "Unmounted $3."; echo 'Not sent yet: 3 changes (a, b, c). Nothing is lost.'"#)
        #expect(try await engine.unmount("/f", keep: false) == 3)
        #expect(try await fake("echo 'Unmounted /f.'").unmount("/f", keep: false) == 0)
        #expect(try await fake("echo 'Not sent yet: 1 change (a). Nothing is lost.'").unmount("/f", keep: false) == 1)
    }

    @Test func commandsAreTypedAsTheBinaryReadsThem() async throws {
        let engine = try fake(#"printf '%s ' "$@" >"$HOME/args"; echo '{"folder":"/f"}'"#)
        let args = { try String(contentsOfFile: engine.environment["HOME"]! + "/args", encoding: .utf8) }
        _ = try await engine.mount("local/--x")
        #expect(try args() == "mount --json -- local/--x ")
        _ = try await engine.unmount("/a b", keep: false, force: true)
        #expect(try args() == "unmount --force -- /a b ")
        _ = try await engine.unmount("/a b", keep: true)
        #expect(try args() == "unmount --keep -- /a b ")
        _ = try? await engine.up(drive: "Field notes", listen: "127.0.0.1:5")
        #expect(try args() == "up --json --drive=Field notes --listen=127.0.0.1:5 ")
    }

    @Test func missingBinary() async {
        let engine = Engine(binary: URL(filePath: "/nonexistent/bonito"), environment: [:])
        #expect(await error { try await engine.run([], timeout: 1) } == .notFound)
    }
}
