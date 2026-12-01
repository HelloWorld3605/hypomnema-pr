import { expect, type Locator } from "@playwright/test"

// Shiki loads its grammar and themes after Streamdown's plain fallback has drawn the code, longer on a slow CI
// machine than the default 5 s; a test that measures highlighted tokens waits this long for them (issue #1474).
export const highlightTimeout = 15_000

const tokens = '[data-streamdown="code-block"] code span[style*="--sdm-c"]'

// highlighted finds a highlighted token of a Markdown code block by its text, waiting for Shiki to colour it.
export async function highlighted(scope: Locator, text: string) {
  const token = scope.locator(tokens).getByText(text, { exact: true })
  await expect(token).toBeVisible({ timeout: highlightTimeout })
  return token
}

// codeContrast waits for the code of scope to be highlighted, and measures every token that has text: the lowest
// contrast of each, by its text. Streamdown's fallback draws whole lines in the text colour while Shiki loads, so
// the wait is for split, a token that only a highlighted line has on its own.
export async function codeContrast(scope: Locator, split: string) {
  await (await highlighted(scope, split)).scrollIntoViewIfNeeded()
  const contrast: Record<string, number> = {}
  for (const token of await scope.locator(tokens).all()) {
    const said = (await token.textContent())?.trim()
    if (said) contrast[said] = await textContrast(token)
  }
  return contrast
}

// textContrast is the lowest WCAG contrast of an element's text colour over what is painted under it: the element
// is captured with its glyphs hidden and each pixel of the capture is a backdrop the text sits on, as
// chat.spec.ts's renderedChatContrast samples the chat.
export async function textContrast(target: Locator) {
  await target.evaluate((element) => element.setAttribute("data-contrast-sample", ""))
  const backdrop = await target.screenshot({
    scale: "css",
    style: "[data-contrast-sample] { -webkit-text-fill-color: transparent !important; }",
  })
  return target.page().evaluate<number>(`(async () => {
    const element = document.querySelector("[data-contrast-sample]");
    element.removeAttribute("data-contrast-sample");
    const canvas = document.createElement("canvas");
    const context = canvas.getContext("2d");
    canvas.width = canvas.height = 1;
    context.fillStyle = getComputedStyle(element).color;
    context.fillRect(0, 0, 1, 1);
    const color = [...context.getImageData(0, 0, 1, 1).data];
    const alpha = color[3] / 255;
    const image = new Image();
    image.src = "data:image/png;base64,${backdrop.toString("base64")}";
    await image.decode();
    canvas.width = image.width;
    canvas.height = image.height;
    context.drawImage(image, 0, 0);
    const { data } = context.getImageData(0, 0, image.width, image.height);
    function luminance(rgb) {
      return rgb.reduce((sum, value, i) => {
        const x = value / 255;
        return sum + [0.2126, 0.7152, 0.0722][i] *
          (x <= 0.04045 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4);
      }, 0);
    }
    let minimum = Infinity;
    for (let i = 0; i < data.length; i += 4) {
      const bg = [data[i], data[i + 1], data[i + 2]];
      const fg = bg.map((v, c) => v * (1 - alpha) + color[c] * alpha);
      const a = luminance(fg) + 0.05, b = luminance(bg) + 0.05;
      minimum = Math.min(minimum, Math.max(a, b) / Math.min(a, b));
    }
    return minimum;
  })()`)
}
