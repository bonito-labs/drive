import Foundation
import Testing
@testable import Bonito
@testable import BonitoKit

@Suite struct ServiceTests {
    @Test func stopUsesTheInstanceFromLaunchAfterSettingsBreak() async throws {
        let engine = try fake(#"""
        case "$1" in
          up) echo '{"url":"http://localhost","server":"mac","drive":"Notes","data":"/test data","server_instance":"our-server","folder":"/test folder","mount_instance":"our-mount"}' ;;
          unmount|down) printf '%s\n' "$@" >>"$HOME/commands" ;;
          *) exit 3 ;;
        esac
        """#)
        let home = try #require(engine.environment["HOME"])
        var made = StartedServices()
        made.record(try await engine.up())
        try "{".write(toFile: home + "/config.json", atomically: true, encoding: .utf8)
        let server = try #require(made.server)
        let mount = try #require(made.mounts["/test folder"])
        _ = try await engine.unmount("/test folder", keep: true, force: true, instance: mount)
        try await engine.down(server)
        let arguments = try String(contentsOfFile: home + "/commands", encoding: .utf8).components(separatedBy: "\n")
        #expect(arguments == ["unmount", "--keep", "--force", "--if-instance=our-mount", "--", "/test folder",
                              "down", "--if-instance=our-server", "--data=/test data", ""])
        #expect(try String(contentsOfFile: home + "/config.json", encoding: .utf8) == "{")
    }

    @Test func existingAndUnidentifiedServicesAreNeverClaimed() async throws {
        var made = StartedServices()
        let engine = try fake(#"echo '{"url":"http://localhost","server":"mac","drive":"Notes","started":false,"data":"/data","folder":"/existing"}'"#)
        made.record(try await engine.up())
        made.record(folder: "/existing", instance: "")
        made.record(folder: "relative", instance: "unidentified")
        #expect(made.server == nil)
        #expect(made.mounts.isEmpty)
        made.record(folder: "/new", instance: "first")
        made.record(folder: "/new", instance: "replacement")
        #expect(made.mounts == ["/new": "replacement"])
        made.removed("/new")
        #expect(made.mounts.isEmpty)
    }

    @Test func olderExternalServicesGetInstructionsInsteadOfAnAutomaticRestart() throws {
        var made = StartedServices()
        let older = AppStatus(version: "2", running: .init(url: "http://localhost", version: "1"),
                              mounts: [.init(server: "mac", drive: "Notes", id: "notes", folder: "/external")])
        #expect(made.updateAdvice(older)?.contains("reopen Bonito Drive") == true)
        made.record(UpResult(server_instance: "ours", data: "/data", url: "http://localhost", server: "mac", drive: "Notes"))
        #expect(!made.canUpdate(["/external"]))
        #expect(made.updateAdvice(older) != nil)
        made.record(folder: "/external", instance: "ours")
        #expect(made.canUpdate(["/external"]))
        #expect(made.updateAdvice(older) == nil)
    }

    @MainActor @Test func anotherFolderWithoutReusingAnInvitation() async throws {
        let engine = try fake(#"""
        case "$1" in
          join)
            [ ! -e "$HOME/used" ] || exit 4
            touch "$HOME/used"
            echo '{"server":"mac","drive":"Field notes"}' ;;
          mount)
            [ "$2" = --json ] && [ "$3" = -- ] && [ "$4" = "mac/Field notes" ] || exit 2
            if [ "$#" -eq 4 ]; then
              echo "bonito mount: $HOME/private is not empty. Choose an empty or new folder." >&2
              exit 1
            fi
            [ "$5" = "$HOME/My New Folder" ] || exit 3
            printf '{"folder":"%s","mount_instance":"new"}\n' "$5" ;;
          *) exit 5 ;;
        esac
        """#)
        let joined = try await engine.join(link: "test")
        let key = joined.server + "/" + (try #require(joined.drive))
        let setup = SetupModel()
        #expect(await setup.putInFinder(key, folder: nil, engine: engine) == nil)
        #expect(setup.error?.contains("empty folder") == true)
        #expect(setup.error?.contains("private") == false)
        let chosen = try #require(engine.environment["HOME"]) + "/My New Folder"
        let result = await setup.putInFinder(key, folder: chosen, engine: engine)
        #expect(result?.folder == chosen)
        #expect(result?.mount_instance == "new")
        #expect(setup.error == nil)
    }
}
