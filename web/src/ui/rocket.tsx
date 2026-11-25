/*!
 * Adapted from https://lucide-animated.com/icons/rocket.
 * MIT License — Copyright (c) 2024-2026 pqoqubbw
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in all
 * copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
 * IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
 * FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
 * AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
 * LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
 * OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
 * SOFTWARE.
 */
import { motion, useReducedMotion } from 'motion/react'

const flame =
  'M4.5 16.5c-1.5 1.26-2 5-2 5s3.74-.5 5-2c.71-.84.7-2.13-.09-2.91a2.18 2.18 0 0 0-2.91-.09z'
const flames = [
  flame,
  'M4.5 16.5c-1.5 1.26-3 5.5-3 5.5s4.74-1 6-2.5c.71-.84.7-2.13-.09-2.91a2.18 2.18 0 0 0-2.91-.09z',
  'M4.5 16.5c-1.5 1.26-2.2 4.8-2.2 4.8s3.94-0.3 5.2-1.8c.71-.84.7-2.13-.09-2.91a2.18 2.18 0 0 0-2.91-.09z',
  'M4.5 16.5c-1.5 1.26-2.8 5.2-2.8 5.2s4.54-0.7 5.8-2.2c.71-.84.7-2.13-.09-2.91a2.18 2.18 0 0 0-2.91-.09z',
  flame,
]

/** One welcome cycle on the form; slow flight only while an action is busy. */
export function Rocket({ mode }: { mode: 'once' | 'running' | 'idle' }) {
  const reduced = useReducedMotion()
  const moving = reduced === false && mode !== 'idle'
  const repeat = moving && mode === 'running' ? Number.POSITIVE_INFINITY : 0

  // Once and running have identical targets. A fresh SVG starts the new
  // timing too: Motion does not restart an animation for repeat alone.
  return (
    <motion.svg
      key={mode}
      aria-hidden="true"
      data-rocket-motion={moving ? mode : 'idle'}
      className="size-6 shrink-0 text-accent"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      initial={{ x: 0, y: 0 }}
      animate={
        moving
          ? { x: [0, 0, -3, 2, -2, 1, -1, 0], y: [0, -3, 0, -2, -3, -1, -2, 0] }
          : { x: 0, y: 0 }
      }
      transition={{ duration: moving ? 6 : 0, ease: 'easeInOut', repeat }}
    >
      <motion.path
        d={flame}
        initial={{ d: flame }}
        animate={{ d: moving ? flames : flame }}
        transition={{ duration: moving ? 2 : 0, ease: 'easeInOut', repeat }}
      />
      <path d="m12 15-3-3a22 22 0 0 1 2-3.95A12.88 12.88 0 0 1 22 2c0 2.72-.78 7.5-6 11a22.35 22.35 0 0 1-4 2z" />
      <path d="M9 12H4s.55-3.03 2-4c1.62-1.08 5 0 5 0" />
      <path d="M12 15v5s3.03-.55 4-2c1.08-1.62 0-5 0-5" />
    </motion.svg>
  )
}
