"""An acceptance receipt must account for the changes picked from the review."""

from unittest import mock

from support import Case

from bonito_drive import Unavailable


class DraftAcceptance(Case):
    def setUp(self) -> None:
        super().setUp()
        self.drive._client.json("POST", self.drive._at + "/drafts", body={"name": "work"}, writes=True)
        self.draft = self.account.open(self.name + "/work")

    def test_inconsistent_receipt_leaves_the_outcome_uncertain(self) -> None:
        with self.draft.change("proposals") as change:
            change.write("a", "one")
            change.write("b", "two")
        review = self.draft.review_draft()
        wire = self.draft._get("/review")
        a, b = (dict(item, reason="blocked") for item in wire["changed"])
        cases = (
            ("unselected entry", ["a"], {"accepted": 0, "left": [b]}),
            ("duplicate entry", ["a", "b"], {"accepted": 0, "left": [a, a]}),
            ("invalid reason", ["a"], {"accepted": 0, "left": [dict(a, reason=True)]}),
            ("inflated count", ["a"], {"accepted": 2, "seq": review.base + 1, "left": []}),
        )
        for label, paths, receipt in cases:
            with self.subTest(label=label), mock.patch.object(
                self.draft._client, "json", side_effect=[wire, receipt]
            ) as request:
                with self.assertRaisesRegex(Unavailable, "history"):
                    self.draft.accept_draft(review, paths)
                self.assertEqual([call.args[0] for call in request.call_args_list], ["GET", "POST"])

    def test_new_ancestors_can_increase_the_accepted_count(self) -> None:
        entry = self.draft.write("new/sub/file", "proposal").entry
        review = self.draft.review_draft()
        wire = self.draft._get("/review")
        incomplete = {"accepted": 1, "seq": review.base + 1, "left": []}
        with mock.patch.object(self.draft._client, "json", side_effect=[wire, incomplete]):
            with self.assertRaises(Unavailable):
                self.draft.accept_draft(review, [entry])
        result = self.draft.accept_draft(review, [entry])
        self.assertEqual((result.accepted, result.left), (3, ()))
        self.assertEqual(self.drive.stat(entry.path).id, entry.id)
