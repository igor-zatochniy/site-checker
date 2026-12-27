// A small view layer: views build plain DOM nodes with h(), and patch() moves
// the page to the new nodes while keeping focus, scroll and typed text.

const SVG_NAMESPACE = 'http://www.w3.org/2000/svg';
const SVG_TAGS = new Set(['svg', 'path', 'rect', 'circle']);
const PROPERTIES = new Set(['value', 'checked', 'indeterminate']);
// The browser owns these after the first render, for example when a person
// opens a <details>.
const BROWSER_OWNED = new Set(['open']);

export function h(tag, props, ...children) {
  const node = SVG_TAGS.has(tag)
    ? document.createElementNS(SVG_NAMESPACE, tag)
    : document.createElement(tag);
  for (const [name, value] of Object.entries(props || {})) {
    if (value === null || value === undefined || value === false) continue;
    if (name === 'key') node.viewKey = String(value);
    else if (name === 'style') setStyle(node, value);
    else if (name.startsWith('on')) listen(node, name.slice(2).toLowerCase(), value);
    else if (PROPERTIES.has(name)) node[name] = value;
    else node.setAttribute(name, value === true ? '' : value);
  }
  node.append(...present(children));
  return node;
}

// A view leaves out a part with null or false.
const present = (children) => children.flat(Infinity).filter((child) => child !== null && child !== undefined && child !== false);

function setStyle(node, style) {
  for (const [name, value] of Object.entries(style)) node.style.setProperty(name, value);
}

function listen(node, type, handler) {
  node.viewHandlers ??= {};
  if (!(type in node.viewHandlers)) node.addEventListener(type, dispatch);
  node.viewHandlers[type] = handler;
}

function dispatch(event) {
  event.currentTarget.viewHandlers[event.type]?.(event);
}

export function patch(container, view) {
  const focused = document.activeElement;
  patchChildren(container, present([view]));
  if (focused && focused !== document.activeElement && focused.isConnected) focused.focus({ preventScroll: true });
}

function patchChildren(parent, wanted) {
  const keyed = new Map();
  for (const child of parent.childNodes) if (child.viewKey !== undefined) keyed.set(child.viewKey, child);

  let cursor = parent.firstChild;
  for (const next of wanted) {
    const current = next.viewKey === undefined ? cursor : keyed.get(next.viewKey);
    if (current && isSame(current, next)) {
      if (current === cursor) cursor = cursor.nextSibling;
      else parent.insertBefore(current, cursor);
      patchNode(current, next);
    } else {
      parent.insertBefore(next, cursor);
    }
  }
  while (cursor) {
    const following = cursor.nextSibling;
    cursor.remove();
    cursor = following;
  }
}

function isSame(current, next) {
  return current.nodeName === next.nodeName && current.viewKey === next.viewKey;
}

function patchNode(current, next) {
  if (current.nodeType === Node.TEXT_NODE) {
    if (current.data !== next.data) current.data = next.data;
    return;
  }
  for (const { name } of [...current.attributes]) {
    if (name !== 'style' && !next.hasAttribute(name) && !BROWSER_OWNED.has(name)) current.removeAttribute(name);
  }
  for (const { name, value } of next.attributes) {
    if (name !== 'style' && !BROWSER_OWNED.has(name) && current.getAttribute(name) !== value) current.setAttribute(name, value);
  }
  if (current.style.cssText !== next.style.cssText) current.style.cssText = next.style.cssText;
  for (const name of PROPERTIES) {
    // Only a person can choose a file, so the page must not clear the choice.
    if (name in next && current[name] !== next[name] && next.nodeName !== 'BUTTON' && next.type !== 'file') current[name] = next[name];
  }
  for (const type of Object.keys(current.viewHandlers || {})) {
    if (!next.viewHandlers?.[type]) current.viewHandlers[type] = undefined;
  }
  for (const [type, handler] of Object.entries(next.viewHandlers || {})) listen(current, type, handler);

  // A textarea holds its text in value, and edited report text belongs to the
  // person who typed it.
  if (current.nodeName === 'TEXTAREA' || current.viewEdited) return;
  patchChildren(current, [...next.childNodes]);
}
