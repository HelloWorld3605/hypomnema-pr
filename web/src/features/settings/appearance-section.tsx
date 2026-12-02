import { Monitor, Moon, Palette, Sun } from "lucide-react"

import { useChatWidth } from "@/components/chat-width-provider"
import { SettingsSection } from "@/components/settings-page"
import { useTheme } from "@/components/theme-provider"
import { Card, CardContent } from "@/components/ui/card"
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
  FieldTitle,
} from "@/components/ui/field"
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

import { ChatBackgroundField } from "./chat-background-field"

const chatWidths = [
  { value: "comfortable", label: "Comfortable" },
  { value: "wide", label: "Wide" },
  { value: "full", label: "Full" },
] as const

const themes = [
  { value: "system", label: "System", icon: Monitor },
  { value: "light", label: "Light", icon: Sun },
  { value: "dark", label: "Dark", icon: Moon },
] as const

type Theme = (typeof themes)[number]["value"]

// AppearanceSection chooses the theme: System, Light or Dark, as OpenClaw's colour mode (a radio group of the three,
// ui/src/pages/config/view-appearance.tsx:320-340, under its palette icon, ui/src/app-navigation.ts:426) and MemoryOS's
// Appearance (web/src/features/identity/appearance-section.tsx) choose it (issue #1377). The choice applies at once and
// stays in this browser, as the theme provider keeps it; the provider's state is what is shown, so the D key and a
// choice made in another tab show here too.
//
// Its three settings are in one card, as Onyx's Appearance holds its colour mode and chat background in one Card
// (web/src/views/SettingsPage.tsx, GeneralSettings, at da837e6): Color mode and Chat width are rows with the control on
// the right of the text, as Onyx's InputHorizontal and t3code's SettingsRow
// (apps/web/src/components/settings/settingsLayout.tsx), and go under it on a narrow card, as OpenClaw's
// stackedOnNarrow; Chat background comes last with its title above the images, as Onyx's InputVertical (issue #1457).
export function AppearanceSection() {
  const { theme, setTheme } = useTheme()

  return (
    <SettingsSection id="appearance" icon={Palette} title="Appearance">
      <Card>
        <CardContent>
          <FieldGroup>
            <Field orientation="responsive">
              <FieldContent>
                <FieldTitle id="color-mode-title">Color mode</FieldTitle>
                <FieldDescription id="color-mode-description">
                  System follows your device&apos;s light or dark mode.
                </FieldDescription>
              </FieldContent>
              {/* A compact group of the three, as OpenClaw's SettingsSegmented (ui/src/components/solid/settings-ui.tsx,
                  .settings-segmented in ui/src/styles/settings-controls.css): a muted frame, the chosen one raised on
                  the card's colour with a shadow and an outline, so it is marked by more than its colour. Forced colours
                  drop the background and the shadow, so there the chosen one is underlined and the focus outline takes
                  Highlight, as OpenClaw's @media (forced-colors: active) rule (settings-controls.css, issue #1484). It stays a
                  radio group whose circles are hidden, as MemoryOS's, here laid transparent over the whole choice as OpenClaw's
                  .settings-segmented__input (ui/src/styles/settings-native-controls.css); its label shows the focus. Three equal
                  parts across the card on a narrow one, each 44px high to tap; beside the text, each as wide as its
                  name. */}
              <div className="rounded-lg bg-muted p-0.5">
                <RadioGroup
                  aria-labelledby="color-mode-title"
                  aria-describedby="color-mode-description"
                  value={theme}
                  onValueChange={(value) => setTheme(value as Theme)}
                  // shadcn's lint takes no class on the group, so a style sets its columns and spacing.
                  style={{ gridTemplateColumns: "repeat(3, minmax(0, 1fr))", gap: "0.125rem" }}
                >
                  {themes.map((t) => (
                    <label
                      key={t.value}
                      htmlFor={`theme-${t.value}`}
                      className="relative flex min-h-11 cursor-pointer items-center justify-center gap-1.5 rounded-md px-2 text-sm font-medium text-muted-foreground transition-colors hover:text-foreground has-focus-visible:outline-2 has-focus-visible:outline-offset-2 has-focus-visible:outline-ring has-data-checked:bg-background has-data-checked:text-foreground has-data-checked:shadow-sm has-data-checked:ring-1 has-data-checked:ring-border @md/field-group:min-h-8 @md/field-group:px-3 dark:has-data-checked:bg-input/50 forced-colors:has-focus-visible:outline-[Highlight] forced-colors:has-data-checked:underline forced-colors:has-data-checked:decoration-2 forced-colors:has-data-checked:underline-offset-3"
                    >
                      <span className="absolute inset-0 flex items-center justify-center opacity-0">
                        <RadioGroupItem id={`theme-${t.value}`} value={t.value} />
                      </span>
                      <t.icon aria-hidden="true" className="size-4 shrink-0" />
                      {t.label}
                    </label>
                  ))}
                </RadioGroup>
              </div>
            </Field>
            <ChatWidthField />
            <ChatBackgroundField />
          </FieldGroup>
        </CardContent>
      </Card>
    </SettingsSection>
  )
}

function ChatWidthField() {
  const { width, setWidth } = useChatWidth()

  return (
    <Field orientation="responsive">
      <FieldContent>
        <FieldLabel htmlFor="chat-width">Chat width</FieldLabel>
        <FieldDescription id="chat-width-description">
          Set how wide messages and the composer can grow on large screens.
        </FieldDescription>
      </FieldContent>
      <Select value={width} items={chatWidths} onValueChange={(value) => value && setWidth(value)}>
        <SelectTrigger id="chat-width" aria-describedby="chat-width-description">
          <SelectValue>{chatWidths.find(({ value }) => value === width)?.label}</SelectValue>
        </SelectTrigger>
        <SelectContent align="end" alignItemWithTrigger={false}>
          {chatWidths.map(({ value, label }) => (
            <SelectItem key={value} value={value}>
              {value === "comfortable" ? "Comfortable (default)" : label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </Field>
  )
}
