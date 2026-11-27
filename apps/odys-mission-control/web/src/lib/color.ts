// Canvas cannot read CSS variables: resolveColor turns a colour token,
// `var(--name)` or `var(--name, fallback)`, into its computed value.
export function resolveColor(css: Pick<CSSStyleDeclaration, 'getPropertyValue'>, c: string): string {
  const m = /^var\(\s*(--[\w-]+)\s*(?:,\s*(.+))?\)$/.exec(c.trim())
  if (!m) return c
  return css.getPropertyValue(m[1]!).trim() || (m[2] ? resolveColor(css, m[2]) : '#888888')
}
