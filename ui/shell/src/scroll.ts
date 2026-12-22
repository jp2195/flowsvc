/** How long a screen has to draw its answer before its place is given up. */
const PATIENCE_MS = 3000

/**
 * Resolves once the page is tall enough to scroll to `top`, true, or false
 * when it never is, the reader has scrolled meanwhile, or they have left.
 * A screen asks for its rows again when it is returned to, so for a moment
 * there is nothing to scroll.
 */
export async function tallEnough(top: number, still: () => boolean): Promise<boolean> {
  const until = Date.now() + PATIENCE_MS
  while (still() && window.scrollY === 0) {
    if (document.documentElement.scrollHeight - window.innerHeight >= top) return true
    if (Date.now() > until) return false
    await new Promise((r) => setTimeout(r, 50))
  }
  return false
}
