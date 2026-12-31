import { html, useLayoutEffect, useRef, useState } from "../lib/html.js";
import { Icon, IconButton } from "../lib/ui.js";
import Panzoom from "../vendor/@panzoom/panzoom.js";

const stops = [.1, .125, .16, .2, .25, .33, .5, .67, .75, 1, 1.25, 1.5, 2, 3, 4, 6, 8, 12, 16];
const maximum = stops.at(-1);

function step(scale, up) {
  // Very large images can fit at less than the first preset.
  if (up) return Math.min(scale * 1.6, stops.find((n) => n > scale * 1.02) ?? maximum);
  return stops.findLast((n) => n < scale / 1.02) ?? scale / 1.6;
}

function bound(offset, dimension, visible, scale) {
  const limit = Math.max(0, (dimension - visible / scale) / 2);
  return Math.max(-limit, Math.min(limit, offset));
}

// Fit can leave space on one axis. Allow panning only on axes that overflow.
function constrain(viewer, size, stage) {
  const scale = viewer.getScale();
  const pan = viewer.getPan();
  const x = bound(pan.x, size.width, stage.clientWidth, scale);
  const y = bound(pan.y, size.height, stage.clientHeight, scale);
  // Panzoom also reads the initial position on a timer after construction.
  viewer.setOptions({ startX: x, startY: y });
  viewer.pan(x, y);
}

// An SVG can leave out its own size. It then fills the stage, and that is its size.
function sizeOf(img) {
  const { naturalWidth: width, naturalHeight: height, clientWidth, clientHeight } = img;
  return clientWidth > width || clientHeight > height
    ? { width: clientWidth, height: clientHeight, fills: true } : { width, height };
}

export function PicturePreview({ url, entry, onError }) {
  const stage = useRef();
  const image = useRef();
  const viewer = useRef();
  const controls = useRef();
  const restoreFocus = useRef();
  const [size, setSize] = useState(null);
  const [fit, setFit] = useState(1);
  const [zoom, setZoom] = useState(null);
  const scale = zoom ?? fit;
  const label = scale < .001 ? "<0.1" : scale < .01 ? (100 * scale).toFixed(1) : Math.round(100 * scale);

  // Resizing at maximum zoom swaps which button is enabled. Focus it after render.
  function moveFocus(action, next) {
    const group = controls.current;
    if (group.querySelector(`.${action}`) === document.activeElement) restoreFocus.current = next;
  }
  useLayoutEffect(() => {
    if (!restoreFocus.current) return;
    controls.current.querySelector(`.${restoreFocus.current}`).focus({ preventScroll: true });
    restoreFocus.current = null;
  }, [zoom]);

  function reset() {
    const active = viewer.current;
    if (!active) return;
    moveFocus("zoom-out", "zoom-in");
    viewer.current = null;
    active.resetStyle();
    active.destroy();
    image.current.style.transform = "";
    setZoom(null);
  }

  useLayoutEffect(() => {
    const box = stage.current;
    if (!size) return;
    const measure = () => {
      if (!box.clientWidth || !box.clientHeight) return;
      if (size.fills) {
        Object.assign(image.current.style, { width: "", height: "" });
        const next = sizeOf(image.current);
        if (next.width !== size.width || next.height !== size.height) return setSize(next);
      }
      setFit(Math.min(1, box.clientWidth / size.width, box.clientHeight / size.height));
    };
    let width = box.clientWidth, height = box.clientHeight;
    measure();
    const observer = new ResizeObserver(() => {
      if (width === box.clientWidth && height === box.clientHeight) return;
      width = box.clientWidth;
      height = box.clientHeight;
      reset();
      measure();
    });
    observer.observe(box);
    return () => {
      observer.disconnect();
      viewer.current?.destroy();
      viewer.current = null;
    };
  }, [size]);

  // Leave the ordinary fitted image alone until someone wants a closer look.
  function setScale(target, point, center = false) {
    if (!size) return;
    const box = stage.current;
    const img = image.current;
    if (target <= fit || (target < scale && target < fit * 1.02 && target !== 1)) {
      reset();
      return;
    }
    const level = Math.min(target, maximum);
    if (level === maximum) moveFocus("zoom-in", "zoom-out");
    const active = viewer.current ??= Panzoom(img, {
      noBind: true, silent: true, canvas: true, cursor: "", minScale: fit, maxScale: maximum, startScale: fit,
      setTransform(el, { x, y, scale }) {
        // Ignore frames queued before a switch back to Fit.
        if (viewer.current === active) el.style.transform = `scale(${scale}) translate(${x}px, ${y}px)`;
      },
    });
    // Panzoom takes focal coordinates relative to the image's transform origin.
    const rect = box.getBoundingClientRect();
    const focal = point && {
      x: (point.clientX - rect.left - rect.width / 2) * level,
      y: (point.clientY - rect.top - rect.height / 2) * level,
    };
    active.zoom(level, { focal });
    if (center) active.pan(0, 0);
    constrain(active, size, box);
    setZoom(level);
  }

  function pan(x, y) {
    const active = viewer.current;
    if (!active) return;
    const scale = active.getScale();
    active.pan(x / scale, y / scale, { relative: true });
    constrain(active, size, stage.current);
  }

  const down = (event) => {
    if (!viewer.current || !event.isPrimary || event.button !== 0) return;
    const box = event.currentTarget;
    box.focus({ preventScroll: true });
    box.setPointerCapture(event.pointerId);
    viewer.current.handleDown(event);
  };
  const drag = (event) => {
    if (!viewer.current || !event.currentTarget.hasPointerCapture(event.pointerId)) return;
    viewer.current.handleMove(event);
    constrain(viewer.current, size, stage.current);
  };
  const wheel = (event) => {
    if (!size || event.ctrlKey || event.metaKey) return;
    if (event.altKey) {
      const delta = event.deltaY || event.deltaX;
      if (!delta) return;
      setScale(scale * Math.exp(-Math.sign(delta) * .25), event);
    } else if (zoom) {
      const unit = event.deltaMode === 1 ? 32 : event.deltaMode === 2 ? stage.current.clientHeight : 1;
      const horizontal = event.shiftKey && !event.deltaX;
      pan(-(horizontal ? event.deltaY : event.deltaX) * unit, horizontal ? 0 : -event.deltaY * unit);
    } else return;
    event.preventDefault();
    event.stopPropagation();
  };
  const keys = (event) => {
    if (!size || event.ctrlKey || event.metaKey || event.altKey || event.isComposing) return;
    const by = event.shiftKey ? 160 : 60;
    const { key } = event;
    const move = { ArrowLeft: [by, 0], ArrowRight: [-by, 0], ArrowUp: [0, by], ArrowDown: [0, -by] }[key];
    if (zoom && event.target === stage.current && move) pan(...move);
    else if (key === "+" || key === "=") setScale(step(scale, true));
    else if (key === "-" || key === "_") setScale(step(scale, false));
    else if (key === "0") setScale(fit);
    else if (key === "1") setScale(1, null, true);
    else return;
    event.stopPropagation();
    event.preventDefault();
  };
  const inspect = (event) => {
    if (!size) return;
    event.currentTarget.focus({ preventScroll: true });
    setScale(zoom ? fit : fit < 1 ? 1 : 2, event);
  };
  const loaded = ({ currentTarget: img }) => {
    if (img.naturalWidth && img.naturalHeight) setSize(sizeOf(img));
  };
  return html`<div class="picture" onKeyDown=${keys}>
    <div class="picture-stage" ref=${stage} role="region" aria-label=${entry.name} tabindex=${size ? 0 : undefined} data-mode=${zoom ? "zoom" : "fit"}
      onDblClick=${inspect} onWheel=${wheel} onPointerDown=${down} onPointerMove=${drag} onLostPointerCapture=${(event) => viewer.current?.handleUp(event)}>
      <img ref=${image} src=${url} alt=${entry.name} style=${zoom ? { width: size.width, height: size.height } : undefined} onLoad=${loaded} onError=${onError} />
    </div>
    ${size && html`<div class="picture-bar">
      <div class="picture-meta">${!size.fills && html`<span>${size.width} × ${size.height}</span>`}
        <a href=${url} target="_blank" rel="noopener noreferrer">Original<${Icon} name="open" /></a>
      </div>
      <div ref=${controls} class="picture-zoom" role="group" aria-label="Image zoom">
        <${IconButton} name="zoomOut" class="zoom-out" label="Zoom out" disabled=${!zoom} onClick=${() => setScale(step(scale, false))} />
        <output aria-label="Current scale">${label}%</output>
        <${IconButton} name="zoomIn" class="zoom-in" label="Zoom in" disabled=${scale >= maximum} onClick=${() => setScale(step(scale, true))} />
        <button type="button" aria-pressed=${!zoom} aria-keyshortcuts="0" onClick=${() => setScale(fit)}>Fit</button>
        <button type="button" aria-pressed=${zoom === 1} aria-keyshortcuts="1" onClick=${() => setScale(1, null, true)}>Actual size</button>
      </div>
    </div>`}
  </div>`;
}
