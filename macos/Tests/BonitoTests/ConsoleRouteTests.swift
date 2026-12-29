import Foundation
import Testing
@testable import Bonito

@MainActor @Suite struct ConsoleRouteTests {
    @Test(arguments: ["Notes #3.md", "Plan%20A.md", "Final?.pdf", "Résumé #2/100% done.txt"])
    func showDroppedFileOpensTheSamePathInAnExistingWindow(name: String) throws {
        let server = URL(string: "http://127.0.0.1")!
        let path = "files/drive/\(name)"
        let (page, route) = ConsoleWindow.destination(path, at: server)
        let opened = try #require(URL(string: route, relativeTo: server.appending(path: "activity/drive")))
        #expect(opened.absoluteString == page.absoluteString)
        #expect(opened.path(percentEncoded: false) == "/" + path)
        #expect(opened.fragment == nil)
        #expect(opened.query == nil)
    }
}
