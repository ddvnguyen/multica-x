/**
 * Compact tier stamp for mobile run surfaces (runs list row, execution-record
 * header). The mobile counterpart of the web `TierBadge`: it shows the run's
 * read-time tier name plus the concrete model on one muted line, since mobile
 * has no hover surface for the badge's tooltip detail.
 *
 * Renders nothing when the run carries neither a tier nor a model stamp — a
 * plain-agent run stays exactly as it was.
 */
import { View } from "react-native";
import { Ionicons } from "@expo/vector-icons";
import { useColorScheme } from "nativewind";
import type { AgentTask } from "@multica/core/types";
import { Text } from "@/components/ui/text";
import { useT } from "@/lib/i18n";
import { runTierLabel } from "@/lib/run-tier-label";
import { THEME } from "@/lib/theme";
import { cn } from "@/lib/utils";

interface Props {
  task: AgentTask;
  className?: string;
}

export function TierStamp({ task, className }: Props) {
  const { t } = useT("issues");
  const { colorScheme } = useColorScheme();
  const theme = THEME[colorScheme === "dark" ? "dark" : "light"];
  const label = runTierLabel(task);
  if (label.text === null) return null;
  const text = label.parked
    ? `${label.text} · ${t("runs.tier.parked")}`
    : label.text;

  return (
    <View
      className={cn("flex-row items-center gap-1", className)}
      accessible
      accessibilityLabel={t("runs.tier.a11y", { name: label.text })}
    >
      <Ionicons name="layers-outline" size={12} color={theme.mutedForeground} />
      <Text className="shrink text-xs text-muted-foreground" numberOfLines={1}>
        {text}
      </Text>
    </View>
  );
}
