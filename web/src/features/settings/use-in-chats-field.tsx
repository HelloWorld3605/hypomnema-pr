import { Field, FieldContent, FieldDescription, FieldLabel } from "@/components/ui/field"
import { Switch } from "@/components/ui/switch"
import { useBots } from "@/features/bots/use-bots"

// UseInChatsField is the "Use in chats" switch of an account being connected (issue #1412), the one its card has
// after, asked before the connect finishes as Onyx asks enable_chat in its connect form
// (web/src/sections/actions/modals/MCPServerDetailsPage.tsx). Below it, one line says who may use the account: the
// Bots with no limit on their Connections, by name, since a limited Bot also needs it on its own list. own marks the
// owner's own account, which a Bot uses only when he asks it himself.
export function UseInChatsField({
  id,
  on,
  own,
  onChange,
}: {
  id: string
  on: boolean
  own?: boolean
  onChange: (next: boolean) => void
}) {
  const bots = useBots()
  const names = (bots.data ?? []).filter((bot) => !bot.connections.limited).map((bot) => bot.name)
  const when = own ? ", only when you ask it yourself" : ""

  return (
    <Field orientation="horizontal">
      <FieldContent>
        <FieldLabel htmlFor={id}>Use in chats</FieldLabel>
        <FieldDescription>
          {!on
            ? "No Bot may use it until you switch it on."
            : names.length > 0
              ? `${names.join(", ")} may use it${when}. A Bot with a limited list also needs it on that list.`
              : `A Bot may use it once its list names it${when}.`}
        </FieldDescription>
      </FieldContent>
      <Switch id={id} checked={on} onCheckedChange={onChange} />
    </Field>
  )
}
