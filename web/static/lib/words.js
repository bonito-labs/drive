const ENDING = /(?:ies|ing|ed|es|s|y|e)$/;

/** One character for one, so that places in it are places in the text. */
const plain = (text) => text.replace(/[^\u0000-\u007f]/g, (letter) => {
  const parts = letter.normalize("NFD");
  return /^.\p{M}+$/u.test(parts) ? parts[0] : letter;
}).toLowerCase().replaceAll("ſ", "s").replaceAll("ς", "σ");

/** The words a search is for, without the ones to leave out. @param {string} query @returns {string[]} */
export function wordsOf(query) {
  const wanted = query.replace(/(^|\s)-(?:"[^"]*"|[\p{L}\p{N}]\S*)/gu, " ");
  return [...new Set(plain(wanted).match(/[\p{L}\p{N}]+/gu) ?? [])];
}

/**
 * Where the text has what a search is for: the query as it was typed or else its words, with other English endings.
 * @param {string} text
 * @param {string} query
 * @returns {{at: number, length: number}[]}
 */
export function placesOf(text, query) {
  const inside = plain(text);
  const whole = plain(query);
  const places = [];
  for (let at = inside.indexOf(whole); whole && at >= 0; at = inside.indexOf(whole, at + whole.length)) places.push({ at, length: whole.length });
  if (places.length) return places;
  const words = wordsOf(query);
  const long = words.filter((word) => word.length > 3);
  const stems = (long.length ? long : words).map((word) => {
    const stem = word.replace(ENDING, "");
    return stem.length > 2 ? { stem, room: 4 } : { stem: word, room: 0 };
  });
  for (const { 0: word, index } of inside.matchAll(/[\p{L}\p{N}]+/gu)) {
    if (stems.some(({ stem, room }) => word.startsWith(stem) && word.length <= stem.length + room)) places.push({ at: index, length: word.length });
  }
  return places;
}
