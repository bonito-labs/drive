import Foundation
import Testing
@testable import BonitoKit

@MainActor private final class SheetStub {
    var question: Question?
    var answer: (@MainActor (Int) -> Void)?
    var retries: [URL] = []
    var closed = false

    func show(page: URL?, untrusted: Bool = false) {
        FailureAnswer.offer("Offline", page: page, untrusted: untrusted, present: { question, answer in
            self.question = question
            self.answer = answer
        }, retry: { [weak self] page in self?.retries.append(page) }, close: { [weak self] in self?.closed = true })
    }
}

@MainActor @Suite struct RecoveryPolishTests {
    private let page = URL(string: "https://drive.example/files/work/Notes%20%233.md")!

    @Test func tryAgainWaitsForTheButtonAndRetriesTheRequestedPage() {
        let sheet = SheetStub()
        sheet.show(page: page)
        #expect(sheet.question == Question("Bonito could not open your files", "Offline", ["Try Again", "Close"]))
        #expect(sheet.retries.isEmpty && !sheet.closed)
        sheet.answer?(0)
        #expect(sheet.retries == [page])
        #expect(!sheet.closed)
    }

    @Test func closeDoesNotRetry() {
        let sheet = SheetStub()
        sheet.show(page: page)
        sheet.answer?(1)
        #expect(sheet.closed && sheet.retries.isEmpty)
    }

    @Test func aRefusedCertificateOffersOnlyClose() {
        let sheet = SheetStub()
        sheet.show(page: page, untrusted: true)
        #expect(sheet.question?.buttons == ["Close"])
        sheet.answer?(0)
        #expect(sheet.closed && sheet.retries.isEmpty)
    }

    @Test(arguments: [true, false])
    func aLoadedPageKeepsItsUploads(untrusted: Bool) {
        let sheet = SheetStub()
        sheet.show(page: nil, untrusted: untrusted)
        #expect(sheet.question?.buttons == ["OK"])
        sheet.answer?(0)
        #expect(!sheet.closed && sheet.retries.isEmpty)
    }

    @Test(arguments: [-1, 2])
    func dismissingWithoutAButtonDoesNothing(reply: Int) {
        let sheet = SheetStub()
        sheet.show(page: page)
        sheet.answer?(reply)
        #expect(!sheet.closed && sheet.retries.isEmpty)
    }
}
