import { createCodePlugin } from "@streamdown/code"
import githubLight from "shiki/themes/github-light.mjs"

export const readableLightTheme = githubLight

export const codePlugin = createCodePlugin({ themes: [readableLightTheme, "github-dark-default"] })
