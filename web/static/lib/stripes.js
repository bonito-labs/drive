import { html, useLayoutEffect, useRef } from "./html.js";
import { when, whenExact } from "./format.js";
import { describeActor } from "./ui.js";

const GAP = 13;
const HEAD = 54;

/**
 * The versions of a file as the stripes on a bonito: newest behind the head, older ones toward the tail.
 * Works as a slider, so arrow keys walk through time.
 * @param {{versions: object[], at: number, onPick: (index: number) => void, now: number, me: object}} props versions newest first
 */
export function Stripes({ versions, at, onPick, now, me }) {
  const scroller = useRef();
  const width = Math.max(312, HEAD + versions.length * GAP + 40);
  const label = (version) => {
    const { name } = describeActor(version.entry.actor, me);
    return `${when(version.time, now)}, ${name}`;
  };

  useLayoutEffect(() => {
    const el = scroller.current;
    const x = HEAD + at * GAP;
    if (x < el.scrollLeft + 20) el.scrollLeft = at === 0 ? 0 : x - 60;
    else if (x > el.scrollLeft + el.clientWidth - 40) el.scrollLeft = x - el.clientWidth + 80;
  }, [at, versions.length]);

  const step = (event) => {
    const next = { ArrowRight: at + 1, ArrowDown: at + 1, ArrowLeft: at - 1, ArrowUp: at - 1, Home: 0, End: versions.length - 1 }[event.key];
    if (next === undefined) return;
    event.preventDefault();
    event.stopPropagation();
    onPick(Math.max(0, Math.min(versions.length - 1, next)));
  };
  const pick = (event) => {
    const x = event.clientX - event.currentTarget.getBoundingClientRect().left;
    onPick(Math.max(0, Math.min(versions.length - 1, Math.round((x - HEAD) / GAP - 0.5))));
  };

  return html`<div class="stripes" ref=${scroller}>
    <svg width=${width} height="64" role="slider" tabindex="0" aria-label="Versions, newest first" aria-valuemin="1" aria-valuemax=${versions.length}
        aria-valuenow=${at + 1} aria-valuetext=${`${label(versions[at])}${at === 0 ? ", current" : ""}`} onKeyDown=${step}
        onPointerDown=${(event) => { event.currentTarget.setPointerCapture(event.pointerId); pick(event); }}
        onPointerMove=${(event) => event.buttons === 1 && pick(event)}>
      <path class="stripes-body" fill-rule="evenodd" d=${`M${width} 4V60H72C38 60 12 51 4.500 39.500 2.500 36.500 8 37.800 8.300 34.500 8.300 32.300 2.400 34.500 1.800 31.500 5 16 38 4 72 4ZM30 25a4.500 4.500 0 1 0 0 9 4.500 4.500 0 0 0 0-9Z`} />
      ${versions.map((version, i) => {
        const x = HEAD + i * GAP;
        const { agent } = describeActor(version.entry.actor, me);
        const reach = Math.min(1, (x - 26) / 70);
        const top = 32 - 21 * reach;
        const bottom = 32 + 21 * reach;
        return html`<path key=${version.seq} class=${`stripe ${agent ? "agent" : ""} ${i === at ? "at" : ""}`}
          d=${`M${x + 9} ${top}h5L${x + 5} ${bottom}h-5Z`}><title>${whenExact(version.time)}, ${label(version).split(", ").at(-1)}</title></path>`;
      })}
    </svg>
  </div>`;
}
