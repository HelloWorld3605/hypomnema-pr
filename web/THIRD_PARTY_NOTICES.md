# Third-party notices

Each adapted file names its source.

- The chat background's opacity limit, CSS palette reading and secondary text colour rule are adapted from OpenClaw's
  `ui/src/components/session-background-opacity.ts`, `ui/src/components/session-background-contrast.ts` and
  `ui/src/styles/session-background.css` at `e0cdb71ce`
  (MIT, Copyright (c) 2026 OpenClaw Foundation). See [OpenClaw](#openclaw).

- The web client's look, parts of its chat components and the dialog's scrolling panel
  (`src/components/ui/dialog.tsx`, `DialogPanel`) are adapted from t3code (https://github.com/pingdotgg/t3code,
  apps/web), MIT, Copyright (c) 2026 T3 Tools Inc.
- A wake-up's card in a chat (`src/features/chat/wake-card.tsx`) is adapted from t3code's
  apps/web/src/components/chat/TimelineSystemDivider.tsx, MarkdownThreadLink.tsx and ThreadContextChip.tsx (MIT,
  Copyright (c) 2026 T3 Tools Inc.), with the icon by status of Orca's
  src/renderer/src/components/native-chat/tools/tasks/NativeChatTaskList.tsx (MIT, Copyright (c) 2026 Lovecast
  Inc.).
- An answered Approval's row in the chat (`src/features/chat/approval-row.tsx`, issue #465) is adapted from t3code's
  apps/web/src/components/chat/TimelinePendingApprovalRow.tsx (MIT, Copyright (c) 2026 T3 Tools Inc.) and AI
  Elements' packages/elements/src/confirmation.tsx (`ConfirmationAccepted`, `ConfirmationRejected`;
  https://github.com/vercel/ai-elements, Apache License 2.0, Copyright 2023 Vercel, Inc.).
- A tool call's row in the chat (`src/features/chat/tool-row.ts`, `ToolRow` in `chat-items.tsx`) is adapted from
  Orca's src/shared/native-chat/tools/native-chat-tool-summary.ts, native-chat-tool-identity.ts
  (`formatToolDuration`) and src/renderer/src/components/native-chat/tools/lines/NativeChatToolLine.tsx (MIT,
  Copyright (c) 2026 Lovecast Inc.), with the verbs of Codex's codex-rs/tui/src/exec_cell/render.rs
  (https://github.com/openai/codex, Apache License 2.0) and the output's 1,000-character preview of OpenMausBot's
  src/components/ToolActivity.tsx (Apache License 2.0).
- Attaching files in the chat (`src/features/chat/attachments.ts`, `attachment-strip.tsx`, `message-files.tsx`) is
  adapted from t3code's apps/web/src/components/chat/useComposerAttachmentIntake.ts, ComposerAttachmentStrip.tsx,
  ComposerImageThumbnail.tsx, TimelineUserMessageRow.tsx and ExpandedImageDialog.tsx and
  apps/web/src/lib/attachmentUploadQueue.ts (MIT, Copyright (c) 2026 T3 Tools Inc.), with the chips of Omnigent's
  web/src/components/ComposerAttachments.tsx (Apache License 2.0), AI Elements' packages/elements/src/attachments.tsx
  (https://github.com/vercel/ai-elements, Apache License 2.0), OpenMausBot's src/components/AttachmentGallery.tsx
  (Apache License 2.0) and assistant-ui's packages/ui/src/components/react/assistant-ui/elements/message-attachment.tsx
  (MIT, Copyright (c) 2026 AgentbaseAI Inc.).
- File icons and extension associations are copied from Material Icon Theme 5.40.0
  (https://github.com/material-extensions/vscode-material-icon-theme), MIT, Copyright (c) 2025 Material Extensions.
  The [license](public/material-file-icons/LICENSE.txt) is shipped with the selected SVGs.
- A chat's draft kept in the browser (`src/features/chat/drafts.ts`, issue #433) follows t3code's
  apps/web/src/composerDraftStore.ts (MIT, Copyright (c) 2026 T3 Tools Inc.) and OpenMausBot's src/lib/drafts.ts
  (Apache License 2.0): a draft a chat with its uploaded files, saved a moment after a write and when the page hides.
  ↑ in the composer bringing back what the chat sent (`src/features/chat/recall.ts`) is adapted from opencode
  (https://github.com/anomalyco/opencode, packages/app/src/composer/suggestions/machine.ts, stepHistory and
  canNavigateHistory), MIT, Copyright (c) 2025 opencode.
- The chat's Runs docked above its composer (`src/features/chat/docked-work.tsx`, `dock-state.ts`) are adapted
  from Orca's src/renderer/src/components/native-chat/tools/tasks/NativeChatDockedTaskList.tsx and
  NativeChatTaskList.tsx (MIT, Copyright (c) 2026 Lovecast Inc.): the strip that opens to its list, its "n of m"
  and a status icon a row. Which strips start open follows t3code's apps/web/src/components/chat/ThreadDetailsCard.tsx
  (MIT, Copyright (c) 2026 T3 Tools Inc.).
- The chat's context meter (`src/features/chat/context-meter.tsx`, `context-meter-state.ts`) is adapted from
  assistant-ui's packages/ui/src/components/react/assistant-ui/elements/context-display.radix.tsx (MIT, Copyright (c)
  2026 AgentbaseAI Inc.) and AI Elements' packages/elements/src/context.tsx (Apache License 2.0) for the ring and its
  card, with the tones, the tick at auto-compaction and the token counts of t3code's
  apps/web/src/components/chat/ThreadDetailsUsage.tsx and apps/web/src/lib/contextWindow.ts (MIT, Copyright (c) 2026
  T3 Tools Inc.).
- The grouping of the work in flight into what needs the owner, what works and what is done
  (`src/features/work/work-state.ts`) is adapted from Orca (https://github.com/stablyai/orca,
  src/renderer/src/components/dashboard), MIT.
- The Machines page's cards, table, meters and actions menu (`src/features/machines`, the meter in
  `src/components/meter.tsx`), the View menu of the Machines and Agents pages, with its Status group that counts
  and filters the list and its columns to show or hide (`columns-menu.tsx`, `column-visibility.ts`), and the list
  pages' header (`PageHeading` in `src/components/page-header.tsx`) are adapted from Beszel (https://github.com/henrygd/beszel,
  internal/site/src/components/systems-table), MIT. The header also follows Orca's settings section
  (https://github.com/stablyai/orca, src/renderer/src/components/settings/section-layout/SettingsSection.tsx), MIT.
- agy's mark (`src/components/icons/antigravity.png`, drawn by `runtime-mark.tsx`) is the Antigravity icon Orca shows
  for it (https://github.com/stablyai/orca, src/shared/agent-icons/antigravity.png), MIT, Copyright (c) 2026 Lovecast
  Inc. The mark belongs to Google.
- GitHub's mark (`src/components/icons/brand-icons.tsx`) is the path Orca uses
  (src/renderer/src/components/icons/GitHubIcon.tsx), MIT. The marks of GitLab, Google, Gmail, Google Calendar,
  Google Drive and Google Docs there are copied from Onyx (https://github.com/onyx-dot-app/onyx,
  web/lib/opal/src/logos), MIT, Copyright (c) 2023-present DanswerAI, Inc. Each mark belongs to its brand.
- Exa's, Tavily's and Firecrawl's marks there are LobeHub's colour icons (https://github.com/lobehub/lobe-icons,
  src/Exa/components/Color.tsx, src/Tavily/components/Color.tsx, src/Firecrawl/components/Color.tsx), MIT,
  Copyright (c) 2023 LobeHub. Parallel's, TinyFish's and You.com's are the marks their websites serve, fetched
  2026-11-14: https://parallel.ai/views/icons/logo-parallel.svg, https://www.tinyfish.ai/TF-Logos/Icon/SVG/TF_ICON.svg
  and https://you.com/icon.svg. Each mark belongs to its brand.
- The DeepSeek, Zhipu, Kimi, MiniMax, Qwen, Xiaomi MiMo, LongCat and xAI marks in
  `src/components/icons/brand-icons.tsx` are LobeHub's mono icons (@lobehub/icons 6.16.0,
  https://github.com/lobehub/lobe-icons), used under the [MIT License](#lobehub). Each mark belongs to its brand.
- The OpenRouter, Qoder, Perplexity, Nvidia, Tencent Hunyuan and TypeSafe AI marks there are LobeHub's mono icons too
  (@lobehub/icons 6.21.0, commit 5034719d101444e1e5931831bdc1a858c9111f8a), under the same license. Each mark
  belongs to its brand.
- Apache Superset's mark there is the path of Simple Icons (https://github.com/simple-icons/simple-icons,
  icons/apachesuperset.svg), CC0 1.0. Apache Superset and its logo are trademarks of The Apache Software
  Foundation.
- Zalo's mark there is the path of Simple Icons (https://github.com/simple-icons/simple-icons, icons/zalo.svg,
  13.21.0), CC0 1.0. Zalo and its logo belong to VNG Corporation.
- The marks of social listening's sources there (Reddit, YouTube, Google Play, App Store, Y Combinator for Hacker
  News, arXiv, DEV, Bluesky, Bilibili, X, TikTok, Instagram, Threads, Zhihu, Weibo and Xiaohongshu) are the paths of
  Simple Icons (https://github.com/simple-icons/simple-icons, icons/reddit.svg, youtube.svg, googleplay.svg,
  appstore.svg, ycombinator.svg, arxiv.svg, devdotto.svg, bluesky.svg, bilibili.svg, x.svg, tiktok.svg,
  instagram.svg, threads.svg, zhihu.svg, sinaweibo.svg and xiaohongshu.svg of
  simple-icons 16.39.0), CC0 1.0; none has a licence of its own in Simple Icons' data. Each mark belongs to its
  brand, and is used as its brand guidelines, where Simple Icons links them, allow: an unaltered mark beside the
  brand's name.
- The grid of chats (`src/features/workbench`) is adapted from Omnigent's grid of sessions
  (https://github.com/omnigent-ai/omnigent, web/src/grid/gridLayout.ts, GridDropTargets.tsx, GridSessionPane.tsx,
  GridSessionsContext.tsx), Apache License 2.0. Where a dropped tab lands in a pane (`dropZone` in
  `grid-layout.ts`) is adapted from Orca's `resolveDropZone` (src/renderer/src/components/tab-group/tab-drop-zone.ts),
  MIT License.
- Reordering the sidebar's Bots (`src/features/shell/reorderable-list.tsx`, `use-sortable-bindings.ts`, issue #470)
  is adapted from Hermes Agent's desktop sidebar (https://github.com/NousResearch/hermes-agent,
  apps/desktop/src/app/chat/sidebar/reorderable-list.tsx and chrome.tsx `SidebarRowGrab`), MIT, Copyright (c) 2025
  Nous Research; each file says what was changed. It runs on dnd-kit (https://github.com/clauderic/dnd-kit,
  `@dnd-kit/core`, `@dnd-kit/sortable`, `@dnd-kit/modifiers`), MIT, Copyright (c) 2021, Claudéric Demers.
- The Files panel (`src/features/files`) follows Omnigent's (web/src/shell/FilesPanel.tsx, FlatFileList.tsx,
  FolderTree.tsx, CodeViewer.tsx, MonacoDiffViewer.tsx, web/src/hooks/useWorkspaceChangedFiles.ts), Apache License
  2.0, and Orca's file explorer (src/renderer/src/components/right-sidebar/file-explorer), MIT License: their
  layout, limits and refresh rules, written again here rather than copied.
- The browser view (`src/features/browser`) is adapted from t3code's server browser: its socket client and frame
  painter (packages/client-runtime/src/preview/serverBrowserStream.ts), its surface's pointer and key handling
  (apps/web/src/browser/ServerBrowserSurface.tsx) and its address row
  (apps/web/src/components/preview/PreviewChromeRow.tsx), MIT, Copyright (c) 2026 T3 Tools Inc.; and from
  OpenMausBot's copy of them, for the letterbox and the pointer's mapping as two functions, the control button
  and its hint, the strip of tabs, and the copy of what the page copied to the device with its notice
  (src/components/browser/StreamSurface.tsx, ChromeRow.tsx, src/lib/copy-text.ts, Apache License 2.0, Copyright
  2026 Milind Soni and OpenMausBot contributors; issue #1375). A tab is named as Orca's is
  (src/renderer/src/components/tab-bar/BrowserTab.tsx, MIT).
- The phone's view (`src/features/device`, issue #417) is adapted from t3code's Device panel: its view, controls
  rail and loading card (apps/web/src/components/device/DeviceStreamView.tsx, DeviceControlsRail.tsx,
  DeviceLoadingView.tsx) and its Android stream client (packages/client-runtime/src/device/stream.ts: the SEMU
  header, the access unit's scan, the codec string, the decoder's configuration, the key codes and the text's
  split), MIT, Copyright (c) 2026 T3 Tools Inc.; laid out as the browser view above. Its frame, side buttons and
  wheel (`frame.ts`, `frame-hooks.ts`, issue #528) are adapted from Orca's emulator pane
  (src/renderer/src/components/emulator-pane: emulator-device-frame-layout.ts, emulator-device-frame.tsx,
  emulator-screen-surface.tsx, emulator-phone-hardware-buttons.tsx, emulator-screen-gesture.ts,
  use-emulator-pane-size.ts, use-emulator-wheel-gesture.ts), MIT, Copyright (c) 2026 Lovecast Inc.; the side buttons
  are pressed as ws-scrcpy's tool box sends them (https://github.com/NetrisTV/ws-scrcpy,
  src/app/googDevice/toolbox/GoogToolBox.ts, MIT, Copyright (C) 2021 by Netris, JSC). Opening the phone in the pane
  to the right of the chat (`openBeside` in `src/features/workbench/moves.ts`) follows Orca's `rightSplit`
  (src/renderer/src/lib/simulator/tabs/ensure-simulator-tab.ts, emulator-right-split-target.ts), MIT.
- The runtime marks (Claude, Codex, pi, opencode) are copied from OpenMausBot
  (https://github.com/milind-soni/OpenMausBot, src/components/ProviderIcons.tsx), Apache License 2.0. omp's mark is
  its own icon (https://github.com/can1357/oh-my-pi, assets/icon.svg), MIT, with its bars in the text colour.
- The model picker (`src/features/agents/model-picker.tsx`, `src/components/icons/model-mark.tsx`) follows
  Omnara's model combobox (frontend/apps/web/src/components/ui/resource-combobox.tsx, Apache License 2.0),
  t3code's model search and row (packages/client-runtime/src/modelSearch.ts,
  apps/web/src/components/chat/ModelListRow.tsx, MIT), and the row with its logo of assistant-ui (https://github.com/assistant-ui/assistant-ui, packages/ui/src/components/
  react/assistant-ui/elements/model-selector.tsx, MIT, Copyright (c) 2026 AgentbaseAI Inc.) and AI Elements
  (https://github.com/vercel/ai-elements, packages/elements/src/model-selector.tsx, Apache License 2.0).
  Gemini's mark (`src/components/icons/brand-icons.tsx`) is copied from Onyx (web/lib/opal/src/logos/gemini.tsx,
  MIT) and Antigravity's from OpenMausBot (src/components/ProviderIcons.tsx, Apache License 2.0). Each mark
  belongs to its brand.
- The titles of a worker's tool calls and the line that says a group of them
  (`src/features/tasks/tool-title.ts`) are adapted from Omnigent (https://github.com/omnigent-ai/omnigent,
  web/src/lib/toolTitle.ts and toolValue.ts), Apache License 2.0. The file says what was changed.
- The Agents pages (`src/features/agents`) are adapted from Omnara (https://github.com/omnara-ai/omnara,
  frontend/apps/web/src/components/agents: the profile cards, the Builder and YAML editor, the model field with its
  effort), from Omnigent (web/src/pages/settings/CustomAgentConfigForm.tsx and SettingsHarnessesSection.tsx: the
  name that cannot change, the description, the words that say whether an agent can run) and from OpenMausBot
  (src/components/bot-settings/HistorySection.tsx: the list of versions; src/components/bot-panel/BackupAis.tsx:
  the ordered list of fallbacks; src/components/ModelPicker.tsx: the effort as a row of choices), all Apache
  License 2.0. Each file says what was changed.
- An agent's avatar (`src/components/agent-avatar.tsx`, `mascot-bodies.ts`, `agent-look.ts`) is OpenMausBot's
  mascot: its bodies (shared/mascot-bodies.ts), its colours (src/lib/mascot.ts), its idle eyes
  (src/components/cursor-face-data.ts) and the way it is drawn (src/components/CursorAvatar.tsx, Avatar.tsx),
  Apache License 2.0. It is drawn still, and the body and colour come from the agent's name.
- The Team page (`src/features/team`) is adapted from OpenMausBot's team map (https://github.com/milind-soni/OpenMausBot
  at 1a4e4da9f, src/components/TeamMapPage.tsx, TeamCanvas.tsx, ComputerNode.tsx, src/lib/team-map.ts,
  team-canvas.ts and team-canvas-computers.ts, and their tests), Apache License 2.0, Copyright 2026 Milind Soni and
  OpenMausBot contributors: the pan, zoom and fit of one CSS transform, the column of Bots joined to the machines by
  polylines, a Bot's status in its order, the list of who hands work to whom and its edges. Each file says what
  was changed.
- Artifacts (`src/features/artifacts`): the locked frame's sandbox (`frame.ts`) is OpenMausBot's
  src/components/app/app-frame-host.ts (Apache License 2.0, Copyright 2026 Milind Soni and OpenMausBot
  contributors), its policy now the server's (third_party/openmausbot/NOTICE); the panel's header (`artifact-panel.tsx`) from AI Elements' packages/elements/src/
  artifact.tsx (https://github.com/vercel/ai-elements, Apache License 2.0, Copyright 2023 Vercel, Inc.).
- The file preview of Artifacts and the Files panel (`src/features/preview`) is copied from MemoryOS, the owner's
  own project (web/src/features/preview), itself after Onyx's web/src/sections/modals/PreviewModal and its variants
  (MIT, Copyright (c) 2023-present DanswerAI, Inc.); each file names its MemoryOS source and what was changed. A PDF
  is drawn by react-pdf (MIT, Copyright (c) 2017–2026 Wojciech Maj) and pdf.js (pdfjs-dist, Apache License 2.0,
  Copyright Mozilla Foundation and contributors), whose image decoders (JBIG2, OpenJPEG) ship under their own
  licences in pdfjs-dist/wasm; a Word document by docx-preview (Apache License 2.0, Copyright Volodymyr
  Baydalka), its output sanitized by DOMPurify (Apache License 2.0 or MPL 2.0, Copyright Cure53 and other
  contributors). The control plane reads a workbook with excelize (github.com/xuri/excelize, BSD 3-Clause,
  Copyright (c) 2016-2026 The excelize Authors, Copyright (c) 2011-2017 Geoffrey J. Teale).
- An Inbox item's comments (`src/features/inbox/inbox-comments.tsx`, issue #1143) are on ReUI's timeline
  (`src/components/reui/timeline.tsx`, installed whole with `shadcn add @reui/timeline`;
  https://github.com/keenthemes/reui, MIT, Copyright (c) 2025 Keenthemes Inc, its license below), and their grouped
  steps (`src/components/chain-of-thought.tsx`) are adapted from AI Elements' packages/elements/src/
  chain-of-thought.tsx (https://github.com/vercel/ai-elements, Apache License 2.0, Copyright 2023 Vercel, Inc.);
  the file says what was changed.
- An MCP app's height bounds and their clamp (`src/features/mcp-apps/mcp-app-state.ts`, issue #1772) are adapted
  from LibreChat's client/src/utils/mcpApps.ts (`MIN_APP_VIEW_HEIGHT`, `MAX_APP_VIEW_HEIGHT`, `clampAppViewHeight`)
  at 7e8c879 (https://github.com/danny-avila/LibreChat, MIT, Copyright (c) 2026 LibreChat). See
  [LibreChat](#librechat). The app's bridge is the MCP Apps extension's own `AppBridge`, a dependency
  (`@modelcontextprotocol/ext-apps`, MIT), not copied.
- The dark canvas lift, tertiary ink token (`--faint-foreground`), `.glass` utility, `.chat-top-fade` masked blur,
  chat composer and bubble radii, and markdown `strong` weight in `src/index.css`, `src/features/chat/conversation.tsx`,
  `src/features/chat/composer.tsx`, `src/features/chat/chat-items.tsx` and `src/components/scroll-to-bottom-button.tsx`
  are adapted from Rakazo (`packages/ui-tokens/src/tokens.css`, `packages/ui-web/src/styles.css`,
  `apps/web/src/pages/shell/chat/chat-top-fade.css`, `apps/web/src/pages/shell/composer/composer.tsx`,
  `apps/web/src/pages/shell/chat/message-view.tsx` and `packages/chat-ui/src/markdown.web.css`), Apache License 2.0,
  Copyright 2026 Rakazo contributors.
- The YAML editor of an agent (`src/features/agents/yaml-editor.tsx`, `monaco-environment.ts`, `yaml.worker.js`)
  is adapted from Omnara (frontend/apps/web/src/components/agents/AgentConfigYamlEditor.tsx,
  monacoEnvironment.ts, yaml.worker.js, and src/styles/editor.ts), Apache License 2.0.

## ReUI

```text
MIT License

Copyright (c) 2025 Keenthemes Inc

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## LobeHub

```text
MIT License

Copyright (c) 2023 LobeHub

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## t3code

t3code's license:

```text
MIT License

Copyright (c) 2026 T3 Tools Inc.

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## opencode

```text
MIT License

Copyright (c) 2025 opencode

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## Hermes Agent

```text
MIT License

Copyright (c) 2025 Nous Research

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## Orca

```text
MIT License

Copyright (c) 2026 Lovecast Inc.

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## Beszel

```text
MIT License

Copyright (c) 2024 henrygd

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## Omnigent

Omnigent is licensed under the Apache License, Version 2.0 (http://www.apache.org/licenses/LICENSE-2.0), whose
text is given under OpenMausBot below. Its repository carries no NOTICE file and no copyright line; the work is
copyright its authors (https://github.com/omnigent-ai/omnigent).

## Codex

Codex is licensed under the Apache License, Version 2.0 (http://www.apache.org/licenses/LICENSE-2.0), whose text
is given under OpenMausBot below. Its NOTICE: "OpenAI Codex, Copyright 2025 OpenAI"
(https://github.com/openai/codex).

## Omnara

Omnara is licensed under the Apache License, Version 2.0 (http://www.apache.org/licenses/LICENSE-2.0), whose
text is given under OpenMausBot below. Its repository carries no NOTICE file; the work is copyright its authors
(https://github.com/omnara-ai/omnara).

## OpenMausBot

OpenMausBot is licensed under the Apache License, Version 2.0 (http://www.apache.org/licenses/LICENSE-2.0). Its
NOTICE:

```text
OpenMausBot
Copyright 2026 Milind Soni and OpenMausBot contributors

OpenMausBot was relicensed from the MIT License to the Apache License,
Version 2.0, with the consent of all contributors whose copyright was
incorporated before the transition.

The Google Antigravity ACP integration adapts release, installation, profile,
authentication, and runtime temporary-folder behavior from T3 Code, Copyright
2026 T3 Tools Inc., used under the MIT License (third_party/t3-code/LICENSE).

Selected-text citation matching adapts T3 Code's assistant citation selection,
Copyright 2026 T3 Tools Inc., used under the MIT License.

The egress gate for the bots' browser (server/browser/egress/) adapts T3 Code's
public-only SOCKS5 proxy for HTML previews and the Linux listener-ownership
scan of its preview port scanner, Copyright 2026 T3 Tools Inc., used under the
MIT License (third_party/t3-code/LICENSE).

Prompt-cache keep-warm (server/cache-keepwarm.ts and
server/drivers/claude-keepwarm.ts) ports the design of Cache Tax,
https://github.com/karanb192/claude-code-mods, Copyright (c) 2026 Karan
Bansal, used under the MIT License (third_party/cache-tax/LICENSE).

Moving a Grok Bot (shared/grok-import.ts and server/grok-local.ts) adapts the
export message, reader repairs, credential refusal and desktop cache reading of
the agent-importers plugin in hermes-official-plugins,
https://github.com/NousResearch/hermes-official-plugins, Copyright (c) 2026
Nous Research, used under the MIT License: Permission is hereby granted, free
of charge, to any person obtaining a copy of this software and associated
documentation files (the "Software"), to deal in the Software without
restriction, including without limitation the rights to use, copy, modify,
merge, publish, distribute, sublicense, and/or sell copies of the Software, and
to permit persons to whom the Software is furnished to do so, subject to the
following conditions: The above copyright notice and this permission notice
shall be included in all copies or substantial portions of the Software. THE
SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED,
INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A
PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR
COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER
IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN
CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.

The secure phone credential transport uses @hpke/core and @hpke/common from
hpke-js, Copyright 2023-2024 Ajitomi Daisuke, used under the MIT License.

The Android companion app bundles a prebuilt WebRTC library for Live calls
(io.github.webrtc-sdk:android), built from the WebRTC project, Copyright (c)
2011, The WebRTC project authors, used under the BSD 3-Clause License. WebRTC
includes third-party components under their own licenses, listed with the
library.

Selected provider icon paths are from Simple Icons, used under CC0 1.0.
The Cohere provider icon path is from Lobe Icons, Copyright 2023 LobeHub,
used under the MIT License.

The model provider catalog bundles provider and model data from models.dev,
https://github.com/anomalyco/models.dev, Copyright (c) 2025 models.dev, used
under the MIT License. Its cache and refresh logic is adapted from OpenCode,
https://github.com/anomalyco/opencode, Copyright (c) 2025 opencode, used under
the MIT License. The full license texts are in third_party/models-dev/LICENSE
and third_party/opencode/LICENSE.

The browser driver's US keyboard layout and key-event rules
(server/browser/cdp/keyboard.ts) come from Puppeteer, Copyright 2017 Google
Inc., used under the Apache License, Version 2.0 (third_party/puppeteer).

The browser driver's action semantics, error messages, limits and test cases,
its copy capture and its browser host diagnosis adapt T3 Code's server
browser (apps/server/src/preview), Copyright 2026 T3 Tools Inc., used under
the MIT License (third_party/t3-code/LICENSE).

The bots' browser service on that driver (server/browser/) adapts T3 Code's
server browser and preview tools: its session control, tab lifecycle,
viewers and screencast pacing, tool definitions and snapshot bound
(apps/server/src/preview and apps/server/src/mcp), Copyright 2026 T3 Tools
Inc., used under the MIT License (third_party/t3-code/LICENSE).

The social post previews template (skills/social-posts/posts.html) adapts the
post card markup and platform styling of MiniMock,
https://github.com/minianon/MiniMock, Copyright (c) 2026 Tushar Bhardwaj, used
under the MIT License (third_party/minimock/LICENSE). Its icon paths are from
Lucide, https://lucide.dev, Copyright Lucide Contributors, used under the ISC
License; the template carries both notices, so every copy of it keeps them.

The browser desktop viewer bundles the unmodified noVNC 1.7.0 library,
Copyright the noVNC authors, under MPL-2.0 and its accompanying licenses.
Attribution, license terms and the corresponding source location are in
public/novnc-NOTICE.txt (novnc-NOTICE.txt in the built UI).
The iOS companion app bundles a prebuilt WebRTC library for Live calls
(stasel/WebRTC), built from the WebRTC project, Copyright (c) 2011, The WebRTC
project authors, used under the BSD 3-Clause License. WebRTC includes
third-party components under their own licenses, listed with the library.

The meeting bot (server/meetings/meetbot.ts) adapts parts of the Google Meet and
Microsoft Teams page handling of Vexa, https://github.com/vexa-ai/vexa (its
meeting join, Google Meet capture and Teams capture modules): lobby, refusal
and removal wording, chat panel and message selectors, speaking indicators and
Teams' display-name rule. Copyright 2025-2026 Vexa.ai Inc. and the Vexa
contributors, used under the Apache License, Version 2.0
(third_party/vexa/LICENSE). The adapted parts were rewritten in our own code;
no Vexa file is included unmodified.
```

OpenMausBot's license:

```text

                                 Apache License
                           Version 2.0, January 2004
                        http://www.apache.org/licenses/

   TERMS AND CONDITIONS FOR USE, REPRODUCTION, AND DISTRIBUTION

   1. Definitions.

      "License" shall mean the terms and conditions for use, reproduction,
      and distribution as defined by Sections 1 through 9 of this document.

      "Licensor" shall mean the copyright owner or entity authorized by
      the copyright owner that is granting the License.

      "Legal Entity" shall mean the union of the acting entity and all
      other entities that control, are controlled by, or are under common
      control with that entity. For the purposes of this definition,
      "control" means (i) the power, direct or indirect, to cause the
      direction or management of such entity, whether by contract or
      otherwise, or (ii) ownership of fifty percent (50%) or more of the
      outstanding shares, or (iii) beneficial ownership of such entity.

      "You" (or "Your") shall mean an individual or Legal Entity
      exercising permissions granted by this License.

      "Source" form shall mean the preferred form for making modifications,
      including but not limited to software source code, documentation
      source, and configuration files.

      "Object" form shall mean any form resulting from mechanical
      transformation or translation of a Source form, including but
      not limited to compiled object code, generated documentation,
      and conversions to other media types.

      "Work" shall mean the work of authorship, whether in Source or
      Object form, made available under the License, as indicated by a
      copyright notice that is included in or attached to the work
      (an example is provided in the Appendix below).

      "Derivative Works" shall mean any work, whether in Source or Object
      form, that is based on (or derived from) the Work and for which the
      editorial revisions, annotations, elaborations, or other modifications
      represent, as a whole, an original work of authorship. For the purposes
      of this License, Derivative Works shall not include works that remain
      separable from, or merely link (or bind by name) to the interfaces of,
      the Work and Derivative Works thereof.

      "Contribution" shall mean any work of authorship, including
      the original version of the Work and any modifications or additions
      to that Work or Derivative Works thereof, that is intentionally
      submitted to Licensor for inclusion in the Work by the copyright owner
      or by an individual or Legal Entity authorized to submit on behalf of
      the copyright owner. For the purposes of this definition, "submitted"
      means any form of electronic, verbal, or written communication sent
      to the Licensor or its representatives, including but not limited to
      communication on electronic mailing lists, source code control systems,
      and issue tracking systems that are managed by, or on behalf of, the
      Licensor for the purpose of discussing and improving the Work, but
      excluding communication that is conspicuously marked or otherwise
      designated in writing by the copyright owner as "Not a Contribution."

      "Contributor" shall mean Licensor and any individual or Legal Entity
      on behalf of whom a Contribution has been received by Licensor and
      subsequently incorporated within the Work.

   2. Grant of Copyright License. Subject to the terms and conditions of
      this License, each Contributor hereby grants to You a perpetual,
      worldwide, non-exclusive, no-charge, royalty-free, irrevocable
      copyright license to reproduce, prepare Derivative Works of,
      publicly display, publicly perform, sublicense, and distribute the
      Work and such Derivative Works in Source or Object form.

   3. Grant of Patent License. Subject to the terms and conditions of
      this License, each Contributor hereby grants to You a perpetual,
      worldwide, non-exclusive, no-charge, royalty-free, irrevocable
      (except as stated in this section) patent license to make, have made,
      use, offer to sell, sell, import, and otherwise transfer the Work,
      where such license applies only to those patent claims licensable
      by such Contributor that are necessarily infringed by their
      Contribution(s) alone or by combination of their Contribution(s)
      with the Work to which such Contribution(s) was submitted. If You
      institute patent litigation against any entity (including a
      cross-claim or counterclaim in a lawsuit) alleging that the Work
      or a Contribution incorporated within the Work constitutes direct
      or contributory patent infringement, then any patent licenses
      granted to You under this License for that Work shall terminate
      as of the date such litigation is filed.

   4. Redistribution. You may reproduce and distribute copies of the
      Work or Derivative Works thereof in any medium, with or without
      modifications, and in Source or Object form, provided that You
      meet the following conditions:

      (a) You must give any other recipients of the Work or
          Derivative Works a copy of this License; and

      (b) You must cause any modified files to carry prominent notices
          stating that You changed the files; and

      (c) You must retain, in the Source form of any Derivative Works
          that You distribute, all copyright, patent, trademark, and
          attribution notices from the Source form of the Work,
          excluding those notices that do not pertain to any part of
          the Derivative Works; and

      (d) If the Work includes a "NOTICE" text file as part of its
          distribution, then any Derivative Works that You distribute must
          include a readable copy of the attribution notices contained
          within such NOTICE file, excluding those notices that do not
          pertain to any part of the Derivative Works, in at least one
          of the following places: within a NOTICE text file distributed
          as part of the Derivative Works; within the Source form or
          documentation, if provided along with the Derivative Works; or,
          within a display generated by the Derivative Works, if and
          wherever such third-party notices normally appear. The contents
          of the NOTICE file are for informational purposes only and
          do not modify the License. You may add Your own attribution
          notices within Derivative Works that You distribute, alongside
          or as an addendum to the NOTICE text from the Work, provided
          that such additional attribution notices cannot be construed
          as modifying the License.

      You may add Your own copyright statement to Your modifications and
      may provide additional or different license terms and conditions
      for use, reproduction, or distribution of Your modifications, or
      for any such Derivative Works as a whole, provided Your use,
      reproduction, and distribution of the Work otherwise complies with
      the conditions stated in this License.

   5. Submission of Contributions. Unless You explicitly state otherwise,
      any Contribution intentionally submitted for inclusion in the Work
      by You to the Licensor shall be under the terms and conditions of
      this License, without any additional terms or conditions.
      Notwithstanding the above, nothing herein shall supersede or modify
      the terms of any separate license agreement you may have executed
      with Licensor regarding such Contributions.

   6. Trademarks. This License does not grant permission to use the trade
      names, trademarks, service marks, or product names of the Licensor,
      except as required for reasonable and customary use in describing the
      origin of the Work and reproducing the content of the NOTICE file.

   7. Disclaimer of Warranty. Unless required by applicable law or
      agreed to in writing, Licensor provides the Work (and each
      Contributor provides its Contributions) on an "AS IS" BASIS,
      WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or
      implied, including, without limitation, any warranties or conditions
      of TITLE, NON-INFRINGEMENT, MERCHANTABILITY, or FITNESS FOR A
      PARTICULAR PURPOSE. You are solely responsible for determining the
      appropriateness of using or redistributing the Work and assume any
      risks associated with Your exercise of permissions under this License.

   8. Limitation of Liability. In no event and under no legal theory,
      whether in tort (including negligence), contract, or otherwise,
      unless required by applicable law (such as deliberate and grossly
      negligent acts) or agreed to in writing, shall any Contributor be
      liable to You for damages, including any direct, indirect, special,
      incidental, or consequential damages of any character arising as a
      result of this License or out of the use or inability to use the
      Work (including but not limited to damages for loss of goodwill,
      work stoppage, computer failure or malfunction, or any and all
      other commercial damages or losses), even if such Contributor
      has been advised of the possibility of such damages.

   9. Accepting Warranty or Additional Liability. While redistributing
      the Work or Derivative Works thereof, You may choose to offer,
      and charge a fee for, acceptance of support, warranty, indemnity,
      or other liability obligations and/or rights consistent with this
      License. However, in accepting such obligations, You may act only
      on Your own behalf and on Your sole responsibility, not on behalf
      of any other Contributor, and only if You agree to indemnify,
      defend, and hold each Contributor harmless for any liability
      incurred by, or claims asserted against, such Contributor by reason
      of your accepting any such warranty or additional liability.

   END OF TERMS AND CONDITIONS

   APPENDIX: How to apply the Apache License to your work.

      To apply the Apache License to your work, attach the following
      boilerplate notice, with the fields enclosed by brackets "[]"
      replaced with your own identifying information. (Don't include
      the brackets!)  The text should be enclosed in the appropriate
      comment syntax for the file format. We also recommend that a
      file or class name and description of purpose be included on the
      same "printed page" as the copyright notice for easier
      identification within third-party archives.

   Copyright [yyyy] [name of copyright owner]

   Licensed under the Apache License, Version 2.0 (the "License");
   you may not use this file except in compliance with the License.
   You may obtain a copy of the License at

       http://www.apache.org/licenses/LICENSE-2.0

   Unless required by applicable law or agreed to in writing, software
   distributed under the License is distributed on an "AS IS" BASIS,
   WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
   See the License for the specific language governing permissions and
   limitations under the License.
```

- The Routines pages and cards (`src/features/routines`) are adapted from OpenMausBot
  (https://github.com/milind-soni/OpenMausBot, Apache License 2.0, Copyright 2026 Milind Soni and OpenMausBot
  contributors): the list with its status mark, one fix and switch (src/components/TriggersPage.tsx,
  automations/parts.tsx, src/lib/automations.ts), the panel (automations/AutomationPanel.tsx), the Bot's short
  list (bot-settings/RoutinesSection.tsx, routines/RoutineList.tsx), the schedule's quick choices, time zone and
  next runs (RoutineCalendarPage.tsx, routines/CronScheduleFields.tsx, routines/cron-editor.ts) and the chat's
  cards (TriggerCard.tsx, RoutineRunCard.tsx); the pills' `choice` variant (`src/components/ui/toggle.tsx`)
  follows its repeat choices. The runs' "Load more" with how many are shown follows OpenClaw
  (https://github.com/openclaw/openclaw, ui/src/components/cron-jobs-pagination.tsx, MIT, Copyright (c) 2026
  OpenClaw Foundation), and the box with the schedule in words beside its expression follows Hermes Agent
  (https://github.com/NousResearch/hermes-agent, apps/desktop/src/app/cron/index.tsx, MIT, Copyright (c) 2025
  Nous Research). Each file says what was changed. The words of a cron schedule on the server
  (`internal/controlplane/orchestration/schedule_words.go`) are adapted from OpenMausBot's shared/cron-label.ts.
- Hypomnema's name beside its mark (`HypomnemaWordmark` in `src/components/icons/brand-icons.tsx`) is drawn with the
  outlines of Fredoka Bold (https://github.com/google/fonts/tree/main/ofl/fredoka), Copyright 2016 The Fredoka
  Project Authors (https://github.com/hafontia/Fredoka-One), SIL Open Font License 1.1
  (https://openfontlicense.org). The font itself is not shipped.
- The Inbox's priority icons and picker (`src/components/ui/priority.tsx`), its status icons and picker
  (`src/features/inbox/status-selector.tsx`), its project picker (`src/components/ui/project-selector.tsx`), the project
  filter (`src/features/inbox/project-filter.tsx`) and the command menu (`src/features/inbox/command-menu.tsx`) are
  copied and adapted from circle (https://github.com/ln-dev7/circle, commit b0ba7dd; mock-data/priorities.tsx,
  mock-data/status.tsx, components/common/issues/status-selector.tsx,
  components/common/projects/priority-selector.tsx, components/layout/sidebar/create-new-issue/priority-selector.tsx
  and project-selector.tsx, components/layout/headers/projects/filter.tsx, components/layout/command-palette.tsx),
  MIT, Copyright (c) 2025 lndev-ui | Circle Template; each file keeps the notice.

## LibreChat

```text
MIT License

Copyright (c) 2026 LibreChat

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## OpenClaw

```text
MIT License

Copyright (c) 2026 OpenClaw Foundation

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```
