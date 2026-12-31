import { html, useEffect, useRef, useState } from "../lib/html.js";
import { Icon, IconButton } from "../lib/ui.js";

/** @param {number} seconds @returns {string} like "3:05" or "1:02:09" */
export function clock(seconds) {
  const whole = Math.floor(seconds);
  const parts = [Math.floor(whole / 60) % 60, whole % 60];
  if (whole >= 3600) parts.unshift(Math.floor(whole / 3600));
  return parts.map((part, i) => (i ? String(part).padStart(2, "0") : part)).join(":");
}

export function SoundPreview({ url, entry, onError }) {
  const audio = useRef();
  const [playing, setPlaying] = useState(false);
  const [muted, setMuted] = useState(false);
  const [at, setAt] = useState(0);
  const [length, setLength] = useState(0);
  const follow = () => setAt(audio.current.currentTime);
  useEffect(() => {
    if (!playing) return;
    let frame = requestAnimationFrame(function next() {
      follow();
      frame = requestAnimationFrame(next);
    });
    return () => cancelAnimationFrame(frame);
  }, [playing]);
  // A failed start also reports an error event, and a new one can interrupt it.
  const toggle = () => (audio.current.paused ? audio.current.play().catch(() => {}) : audio.current.pause());
  const seek = (event) => {
    audio.current.currentTime = event.target.value;
    follow();
  };
  return html`<div class="media">
    <span class="empty-icon"><${Icon} name="audio" /></span>
    <div class="player" role="group" aria-label=${entry.name}>
      <audio ref=${audio} preload="metadata" src=${url} onError=${onError} onTimeUpdate=${follow}
        onPlay=${() => setPlaying(true)} onPause=${() => setPlaying(false)} onVolumeChange=${() => setMuted(audio.current.muted)}
        onDurationChange=${() => setLength(Number.isFinite(audio.current.duration) ? audio.current.duration : 0)} />
      <${IconButton} name=${playing ? "pause" : "play"} class="player-start" label=${playing ? "Pause" : "Play"} onClick=${toggle} />
      <span class="player-time">${clock(at)}</span>
      <input type="range" min="0" max=${length || 1} step="any" value=${at} disabled=${!length} aria-label="Position" aria-valuetext=${`${clock(at)} of ${clock(length)}`}
        style=${{ "--played": `${length ? Math.min(100, (100 * at) / length) : 0}%` }} onInput=${seek} />
      <span class="player-time">${clock(length)}</span>
      <${IconButton} name=${muted ? "muted" : "sound"} label=${muted ? "Unmute" : "Mute"} onClick=${() => { audio.current.muted = !muted; }} />
    </div>
  </div>`;
}
