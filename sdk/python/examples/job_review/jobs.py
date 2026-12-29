"""Record one file per save and hand a finished, JSON-compatible job to a supervisor."""

from __future__ import annotations

from dataclasses import asdict, dataclass, field
from typing import TypedDict

from bonito_drive import Drive, Entry, UndoPreview, UndoResult


class Save(TypedDict):
    seq: int
    id: str
    rev: int
    path: str
    actor: dict[str, str]
    inputs: list[dict[str, object]]


class Job(TypedDict):
    name: str
    drive: str
    epoch: str
    start: int
    end: int
    saves: list[Save]


def describe(drive: Drive, seq: int, entry: Entry) -> Save:
    origin = drive.inputs(entry)
    commit = origin.commit
    if origin.incomplete or commit is None or commit.seq != seq:
        raise ValueError("Cannot verify the original save. Check history.")
    actor = commit.actor
    return Save(seq=seq, id=entry.id, rev=entry.rev, path=entry.path,
                actor=dict(user=actor.user, label=actor.label, kind=actor.kind, session=actor.session),
                inputs=[asdict(ref) for ref in commit.reads])


class Recording:
    def __init__(self, agent: Drive, name: str) -> None:
        if not name.strip():
            raise ValueError("Give the job a name.")
        self.agent, self.name = agent, name
        self.start = agent.info()
        self.saves: list[Save] = []
        self.closed = False

    def write(self, target: str | Entry, text: str, *sources: Entry) -> Entry:
        if self.closed:
            raise ValueError("Start a new job.")
        self.closed = True  # Never finish a job with an unconfirmed save.
        change = self.agent.change(self.name)
        change.record_reads(*sources)
        change.write(target, text)
        commit = change.commit()
        written, = commit.results
        # A no-op can return the drive head, which may belong to another job.
        if written.outcome != "applied":
            raise ValueError("No new save to record. Check history.")
        self.saves.append(describe(self.agent, commit.seq, written.entry))
        self.closed = False
        return written.entry

    def finish(self) -> Job:
        end = self.agent.info()
        if self.closed or not self.saves or (end.id, end.epoch) != (self.start.id, self.start.epoch):
            raise ValueError("Cannot finish this job. Check history.")
        self.closed = True
        return Job(name=self.name, drive=end.id, epoch=end.epoch,
                   start=self.start.seq, end=end.seq, saves=self.saves.copy())


@dataclass(frozen=True)
class Review:
    name: str
    plan: UndoPreview = field(repr=False)

    def confirm(self, drive: Drive, answer: str) -> UndoResult | None:
        if answer != f"undo {self.name}":
            return None
        result = drive.undo(self.plan, message=f"Undo {self.name}")
        if result.seqs != self.plan.seqs or result.done != self.plan.done or result.left or not result.commits:
            raise ValueError("Undo differed from the review. Check history before continuing.")
        return result


def review(drive: Drive, job: Job) -> Review:
    info = drive.info()
    if (info.id, info.epoch) != (job["drive"], job["epoch"]):
        raise ValueError("This job belongs to a different drive or history.")

    # Only the returned commit IDs select saves. Other jobs can run between them.
    seqs = tuple(save["seq"] for save in job["saves"])
    if (not seqs or tuple(sorted(set(seqs))) != seqs
            or not job["start"] < seqs[0] <= seqs[-1] <= job["end"] <= info.seq):
        raise ValueError("Check the job boundaries.")
    print(f"Review {job['name']} on {info.name} (start after #{job['start']}, end #{job['end']})")
    for save in job["saves"]:
        event = next(drive.changes(after=save["seq"] - 1), None)
        if (event is None or event.seq != save["seq"] or event.entry.id != save["id"]
                or event.message != job["name"] or event.entry.kind != "file"
                or describe(drive, event.seq, event.entry) != save):
            raise ValueError("The job receipt does not match history.")
        actor = save["actor"]
        reads = ", ".join(f"{r['id']}@{r['rev']}" for r in save["inputs"])
        print(f"  #{save['seq']} {actor['label']} (session {actor['session']}) "
              f"wrote {save['path']} [{save['id']}@{save['rev']}]")
        print(f"    Read {reads}" if reads else "    No inputs recorded")

    plan = drive.preview_undo(seqs)
    actions = {"deleted": "Trash", "merged": "Remove the edit from", "reverted": "Revert"}
    for step in plan.done:
        print(f"  {actions.get(step.action, step.action)} {step.path} [{step.id}]")
        if step.shared_create:
            print("  Another save requested this file too.")
    for step in plan.left:
        print(f"  Needs a person: {step.path} {step.lines} {step.text}")
    if plan.scope:
        print(plan.scope)
    if (plan.seqs != seqs or not plan.review.strip() or plan.scope or plan.left
            or {s.id for s in plan.done} != {s["id"] for s in job["saves"]}
            or any(s.shared_create or s.lines or s.action not in actions for s in plan.done)):
        raise ValueError("Stop. Review the whole job with a person before undoing any part.")
    return Review(job["name"], plan)
