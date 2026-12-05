import { Eye, EyeOff } from "lucide-react"

import { Button } from "@/components/ui/button"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { usePrivacyMask } from "@/hooks/use-privacy"

// PrivacyToggle is the 1-click screen-share masking switch, learned from OmniRoute's AccountEmailVisibilitySetting
// and 9router-go's privacy toggle: masks account emails and labels across Models, Provider, and Usage screens.
export function PrivacyToggle() {
  const { masked, toggle } = usePrivacyMask()

  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <Button
            variant={masked ? "secondary" : "outline"}
            size="sm"
            aria-pressed={masked}
            onClick={toggle}
          >
            {masked ? <EyeOff data-icon="inline-start" /> : <Eye data-icon="inline-start" />}
            {masked ? "Accounts masked" : "Mask accounts"}
          </Button>
        }
      />
      <TooltipContent>
        {masked
          ? "Account emails and labels are masked for screen sharing. Click to show them."
          : "Mask account emails and labels across Models, Providers, and Usage for screen sharing."}
      </TooltipContent>
    </Tooltip>
  )
}
