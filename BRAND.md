# Brand

**Idea.** The mark is a lower-case r built from blocks. The last block is orange and
slightly turned: a lost piece on its way back to its place.

**Files** in `assets/branding`: `logo.svg` and `logo-light.svg` for light backgrounds,
`logo-dark.svg` for dark ones, `logo-mono.svg` for one colour, `logo.png` and
`logo-dark.png` with a transparent background, `icon.svg` and `icon.png` for square
places, `favicon.svg`, `banner-light.svg`, `banner-dark.svg` and `banner-dark.png` for
the README, `social-preview.png` (1280 x 640) for link previews. `src/build.mjs`
generates all of them.

| Colour | Hex | Use |
|---|---|---|
| Ink | `#12241D` | text and mark on light, background of dark assets |
| Paper | `#F4F0E6` | text and mark on dark |
| Rescue orange | `#FF5C1A` | the returning block; accents |
| Moss | `#5B6B63` | secondary text on light |
| Mist | `#9DB0A6` | secondary text on dark |

**Contrast.** Ink on paper is about 14:1. Orange on ink is about 5:1 and fine for text;
orange on white is about 3:1, so use it there only for shapes and never for text.

**Type.** IBM Plex Mono (SIL Open Font License), bold for the name, always lower case.
The files contain outlines, so the font is not needed to show them.

**Space.** Keep one block of the mark free on every side. Smallest size: 16 px for the
icon, 80 px wide for the logo.

**Please do not** straighten the orange block, recolour single blocks, or add shadows
and gradients.

**In the terminal** recoup uses the reader's own 16 colours: cyan for numbers, green
for added and restored, red for removed and lost, yellow for anything uncertain. The
text says the same without colour. `demo/demo.tape` has the theme of the recording.
