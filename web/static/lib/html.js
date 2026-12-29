import { Component, h } from "../vendor/preact.js";
import htm from "../vendor/htm.js";

export * from "../vendor/preact.js";
export * from "../vendor/hooks.js";

export const html = htm.bind(h);

function changed(a, b) {
  for (const key in a) if (!(key in b)) return true;
  for (const key in b) if (!Object.is(a[key], b[key])) return true;
  return false;
}

/**
 * Skips re-rendering while the props stay shallowly equal.
 * @template P
 * @param {(props: P) => any} view
 * @returns {(props: P) => any}
 */
export function memo(view) {
  return class extends Component {
    shouldComponentUpdate(next) {
      return changed(this.props, next);
    }

    render() {
      return h(view, this.props);
    }
  };
}
