import Foundation
import Testing
@testable import BonitoKit

@Suite struct MountReadTests {
    private func shown(_ fields: String, doing: Activity = Activity()) throws -> Shown {
        let json = #"""
        {"version":"1","servers":[{"name":"studio","url":"http://127.0.0.1:1","local":false,"drives":[{"id":"d","name":"Notes"}]}],
         \#(fields)}
        """#
        let status = try JSONDecoder().decode(AppStatus.self, from: Data(json.utf8))
        return Shown.of(status, doing, saving: Unsent.of(status))
    }

    @Test func failedJournalAndMissingRecord() throws {
        for mounts in [
            #"[]"#,
            #"[{"server":"studio","drive":"Notes","drive_id":"d","folder":"/f","on":false,"stopped":true}]"#,
            #"[{"server":"studio","drive":"Notes","drive_id":"d","folder":"/f","on":false,"unsent":2}]"#,
        ] {
            let state = try shown(#""mounts_unread":true,"mounts":\#(mounts)"#)
            #expect(state.line == "Can’t check if everything is saved")
            #expect(state.icon == .attention)
        }
    }

    @Test func currentUploadAndSuccessfulRead() throws {
        var doing = Activity()
        doing.uploads = 1
        let active = try shown(#""mounts_unread":true,"mounts":[]"#, doing: doing)
        #expect(active.line == "Uploading 1 file")
        let recovered = try shown(#""mounts":[{"server":"studio","drive":"Notes","drive_id":"d","folder":"/f","on":false}]"#)
        #expect(recovered.line == "Everything is saved")
        #expect(recovered.icon == .normal)
    }
}
