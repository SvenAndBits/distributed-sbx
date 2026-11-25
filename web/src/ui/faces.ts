/**
 * A terminal catching up with the faces it is drawn in.
 *
 * The terminal family is four files — regular, bold, italic, bold-italic — and a
 * pane opens on whichever of them the browser already has. What it does about
 * the rest arriving is here, away from the component, because it is the part
 * that can be wrong: a face that lands after a row was drawn is already in the
 * GPU renderer's glyph atlas at a stand-in's advance width, and stays there,
 * half a cell out of the grid, for as long as the pane lives.
 */

/**
 * Whether a terminal has to be redrawn, given how many of its faces have
 * arrived and how many it was last drawn with.
 *
 * Two things happen as the files land, and only the first is obvious. The family
 * moves off the fallback the moment the regular face is here — waiting for all
 * four would leave a terminal in the wrong family over a slow italic. The rest
 * is what used to be missed: every later face is owed a redraw too, or the atlas
 * keeps what was drawn without it.
 */
export function redrawNeeded(state: {
  arrived: number
  drawn: number
  promoted: boolean
  regular: boolean
}): boolean {
  return state.promoted ? state.arrived !== state.drawn : state.regular
}

/** What a terminal has to be able to do to be put back on the grid. */
interface Drawn {
  options: { fontFamily?: string }
  rows: number
  refresh(start: number, end: number): void
}

/** What holds the glyphs already drawn, when the renderer is the GPU one. */
interface Atlas {
  clearTextureAtlas(): void
}

/**
 * Draws `screen` again in `font`, now that a face has arrived.
 *
 * Three things, none of which the others cover. The family is what xterm
 * measures the cell from. The atlas is where the glyphs it has already
 * rasterized live, and it is not rebuilt by a family it already has — there is
 * none to clear when WebGL was refused and xterm is drawing to the DOM. The
 * refresh is what puts the rows back on screen in what is now available.
 */
export function redraw(screen: Drawn, font: string, atlas: Atlas | null, refit: () => void): void {
  screen.options.fontFamily = font
  atlas?.clearTextureAtlas()
  refit()
  screen.refresh(0, screen.rows - 1)
}
