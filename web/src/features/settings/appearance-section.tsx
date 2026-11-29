import { Monitor, Moon, Palette, Sun } from "lucide-react"

import { useChatWidth } from "@/components/chat-width-provider"
import { SettingsSection } from "@/components/settings-page"
import { useTheme } from "@/components/theme-provider"
import { Field, FieldLabel, FieldTitle } from "@/components/ui/field"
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
export function AppearanceSection() {
  const { theme, setTheme } = useTheme()

  return (
    <SettingsSection
      id="appearance"
      icon={Palette}
      title="Appearance"
      note="System follows your device's light or dark mode."
    >
      <RadioGroup
        aria-label="Theme"
        value={theme}
        onValueChange={(value) => setTheme(value as Theme)}
        // Three in a row, as MemoryOS's grid-cols-3; shadcn's lint takes no class on the group, so a style sets it.
        style={{ gridTemplateColumns: "repeat(3, minmax(0, 1fr))" }}
      >
        {themes.map((t) => (
          <FieldLabel key={t.value} htmlFor={`theme-${t.value}`}>
            {/* flex-wrap: at 320px the radio, icon and name do not fit one line in a third of the row, so the name goes under the radio. */}
            <Field orientation="horizontal" style={{ flexWrap: "wrap" }}>
              <RadioGroupItem id={`theme-${t.value}`} value={t.value} />
              <FieldTitle>
                <t.icon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
                {t.label}
              </FieldTitle>
            </Field>
          </FieldLabel>
        ))}
      </RadioGroup>
      <ChatWidthField />
      <ChatBackgroundField />
    </SettingsSection>
  )
}

function ChatWidthField() {
  const { width, setWidth } = useChatWidth()

  return (
    <Field orientation="horizontal">
      <FieldLabel htmlFor="chat-width">Chat width</FieldLabel>
      <Select value={width} items={chatWidths} onValueChange={(value) => value && setWidth(value)}>
        <SelectTrigger id="chat-width">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {chatWidths.map(({ value, label }) => (
            <SelectItem key={value} value={value}>
              {label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </Field>
  )
}
