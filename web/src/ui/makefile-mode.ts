import type { StreamParser } from '@codemirror/language'
import { simpleMode } from '@codemirror/legacy-modes/mode/simple-mode'

/**
 * A Makefile mode, because neither CodeMirror nor its legacy-mode collection
 * has ever shipped one and this repository is read through its `Makefile`s —
 * `make` is the entrypoint, so the file an operator opens first has no
 * colours without this.
 *
 * Five ideas, which is what a Makefile is: a comment, a directive, a target,
 * an assignment, and a variable reference. Recipe bodies are shell and are
 * left plain rather than mis-tokenised by a mode that is not one — the
 * variable references inside them still colour, which is the part that is
 * hard to read.
 *
 * Loaded as its own chunk like every other grammar, so it costs the main
 * bundle nothing.
 */
export const makefile: StreamParser<unknown> = simpleMode({
  start: [
    { regex: /#.*/, token: 'comment' },
    {
      regex:
        /\b(?:ifeq|ifneq|ifdef|ifndef|else|endif|include|-include|sinclude|export|unexport|define|endef|override|undefine|vpath)\b/,
      token: 'keyword',
    },
    // `.PHONY`, `.DEFAULT_GOAL` and the rest of make's own special targets.
    { sol: true, regex: /\.[A-Z_]+\b/, token: 'keyword' },
    // A target: a name at the start of a line up to its colon. A recipe line
    // begins with a tab, which this cannot match.
    { sol: true, regex: /[^\s:=#][^:=#]*(?=:)/, token: 'def' },
    { regex: /\$[({][^)}]*[)}]/, token: 'variableName' },
    // `$@`, `$<`, `$^` and the other automatic variables.
    { regex: /\$[@<^*?%+|]/, token: 'variableName' },
    { regex: /"(?:[^\\"]|\\.)*"?/, token: 'string' },
    { regex: /'(?:[^\\']|\\.)*'?/, token: 'string' },
    { regex: /[:+?!]?=/, token: 'operator' },
  ],
})
