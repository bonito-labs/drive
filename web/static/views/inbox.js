import { html, useEffect, useMemo } from "../lib/html.js";
import { LastChange, Time } from "../lib/entry.js";
import { plural } from "../lib/format.js";
import { useSharedNeeds } from "../lib/needs.js";
import { Bar, Nav, Title } from "../lib/page.js";
import { Link, urlFor } from "../lib/router.js";
import { useNow, useStore } from "../lib/store.js";
import { Actor, Button, Empty, Icon, Loading, Name, Notice, cause } from "../lib/ui.js";
import { myDraft } from "./drafts.js";

// The shared list already excludes discarded and unchanged drafts. Fetch a diff
// only when someone opens the review, since that can update the draft.
export function InboxView() {
  const { info, me } = useStore();
  const { drafts, draftError, ready, reload } = useSharedNeeds();
  const now = useNow();
  useEffect(() => { document.title = `Review inbox - ${info.name} - Bonito Drive`; }, [info.name]);
  const { requests, others, changes } = useMemo(() => {
    const requests = [], others = [];
    let changes = 0;
    for (const draft of drafts) {
      changes += draft.changes;
      if (info.write && draft.asked && !myDraft(draft, me)) requests.push(draft);
      else others.push(draft);
    }
    requests.sort((a, b) => Date.parse(b.asked.time) - Date.parse(a.asked.time));
    others.sort((a, b) => Date.parse(b.worked) - Date.parse(a.worked));
    return { requests, others, changes };
  }, [drafts, info.write, me.user.id]);

  const section = (title, items, requested) => items.length > 0 && html`<section>
    <h2>${title}</h2>
    <ul aria-label=${title}>
      ${items.map((draft) => html`<li key=${draft.id}>
        <${Link} href=${urlFor("needs", info.id, `draft/${draft.id}`)}>
          <div>
            <strong><${Name}>${draft.name}<//></strong>
            <p>${requested
              ? html`<${LastChange} actor=${draft.asked.by} me=${me} now=${now} time=${draft.asked.time} verb="asked for a review" />`
              : html`<${Actor} actor=${draft.creator} me=${me} /> · Last updated <${Time} at=${draft.worked} now=${now} />`}
              ${draft.folder && html` · <${Name}>${draft.folder}<//>`}
              ${draft.behind > 0 && ` · ${plural(draft.behind, "commit")} behind`}</p>
          </div>
          <span>${plural(draft.changes, "change")}</span><${Icon} name="right" />
        <//>
      </li>`)}
    </ul>
  </section>`;

  return html`<${Bar}><${Nav}><${Title}>Review inbox<//><//><//>
    ${draftError && html`<${Notice} tone="error" action=${html`<${Button} onClick=${reload}>Try again<//>`}>
      Couldn’t refresh drafts. ${cause(draftError)}<//>`}
    ${drafts.length ? html`<div class="review-inbox">
      <p role="status">${plural(drafts.length, "draft")} · ${plural(changes, "change")}${!info.write && " · Read only"}</p>
      ${section("Review requested", requests, true)}
      ${section(requests.length ? "Other drafts" : "Drafts with changes", others, false)}
    </div>` : !draftError && (ready
      ? html`<${Empty} icon="check" title="No drafts to review">Drafts appear here when an agent or teammate changes a file.<//>`
      : html`<${Loading} label="Checking drafts" />`)}`;
}
