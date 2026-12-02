// A Sankey layout: nodes in columns, each as tall as the traffic through
// it, and links as bands from one column to the next. Pure, so the
// geometry is tested without drawing.

export interface SankeyNodeIn {
  /** Which column, from 0 at the left. */
  column: number
  label: string
}

export interface SankeyLinkIn {
  /** Indexes into the nodes: a node in one column and one in the next. */
  source: number
  target: number
  value: number
}

export interface SankeyNode extends SankeyNodeIn {
  /** Traffic through the node: the larger of what enters and what leaves. */
  value: number
  /** Rank within its column, largest first. */
  rank: number
  x: number
  y: number
  h: number
}

export interface SankeyLink extends SankeyLinkIn {
  /** The band, as an SVG path: two curves and the edges between them. */
  d: string
  /** The band's thickness. */
  w: number
}

export interface SankeyOptions {
  width: number
  height: number
  nodeWidth: number
  /** Vertical space between two nodes in a column. */
  gap: number
  /** Room left and right of the outer columns, for labels. */
  padX: number
}

/**
 * Lays out the nodes and links. Every column shares one scale -- the one
 * that fits the fullest column -- so a band is as thick at both ends and
 * the same traffic is the same height anywhere. Within a column nodes are
 * largest first, top down; bands leave and arrive in the order of the
 * nodes at their other end, so they cross as little as they can.
 */
export function layoutSankey(
  nodesIn: SankeyNodeIn[],
  linksIn: SankeyLinkIn[],
  o: SankeyOptions,
): { nodes: SankeyNode[]; links: SankeyLink[] } {
  const inSum = new Array<number>(nodesIn.length).fill(0)
  const outSum = new Array<number>(nodesIn.length).fill(0)
  for (const l of linksIn) {
    outSum[l.source] += l.value
    inSum[l.target] += l.value
  }
  const columns = Math.max(0, ...nodesIn.map((n) => n.column)) + 1
  const nodes: SankeyNode[] = nodesIn.map((n, i) => ({ ...n, value: Math.max(inSum[i], outSum[i]), rank: 0, x: 0, y: 0, h: 0 }))

  const byColumn: number[][] = Array.from({ length: columns }, () => [])
  nodes.forEach((n, i) => byColumn[n.column].push(i))
  for (const col of byColumn) col.sort((a, b) => nodes[b].value - nodes[a].value || a - b)

  const scale = Math.min(
    ...byColumn.map((col) => {
      const total = col.reduce((s, i) => s + nodes[i].value, 0)
      const room = o.height - o.gap * Math.max(0, col.length - 1)
      return total > 0 ? room / total : Infinity
    }),
  )
  const k = Number.isFinite(scale) ? scale : 0
  const span = o.width - 2 * o.padX - o.nodeWidth
  byColumn.forEach((col, c) => {
    const x = o.padX + (columns > 1 ? (c * span) / (columns - 1) : span / 2)
    const used = col.reduce((s, i) => s + nodes[i].value * k, 0) + o.gap * Math.max(0, col.length - 1)
    let y = (o.height - used) / 2
    col.forEach((i, rank) => {
      const n = nodes[i]
      n.rank = rank
      n.x = x
      n.y = y
      n.h = n.value * k
      y += n.h + o.gap
    })
  })

  // Where each band starts on its source and ends on its target.
  const outAt = nodes.map((n) => n.y)
  const inAt = nodes.map((n) => n.y)
  const order = linksIn.map((_, i) => i)
  const sourceOrder = [...order].sort((a, b) => nodes[linksIn[a].target].y - nodes[linksIn[b].target].y)
  const targetOrder = [...order].sort((a, b) => nodes[linksIn[a].source].y - nodes[linksIn[b].source].y)
  const sy = new Array<number>(linksIn.length)
  const ty = new Array<number>(linksIn.length)
  for (const i of sourceOrder) {
    sy[i] = outAt[linksIn[i].source]
    outAt[linksIn[i].source] += linksIn[i].value * k
  }
  for (const i of targetOrder) {
    ty[i] = inAt[linksIn[i].target]
    inAt[linksIn[i].target] += linksIn[i].value * k
  }

  const f = (v: number) => Number(v.toFixed(2))
  const links: SankeyLink[] = linksIn.map((l, i) => {
    const w = l.value * k
    const x0 = nodes[l.source].x + o.nodeWidth
    const x1 = nodes[l.target].x
    const xm = (x0 + x1) / 2
    const [a, b] = [sy[i], ty[i]]
    const d =
      `M${f(x0)},${f(a)}C${f(xm)},${f(a)} ${f(xm)},${f(b)} ${f(x1)},${f(b)}` +
      `L${f(x1)},${f(b + w)}C${f(xm)},${f(b + w)} ${f(xm)},${f(a + w)} ${f(x0)},${f(a + w)}Z`
    return { ...l, d, w }
  })
  return { nodes, links }
}
