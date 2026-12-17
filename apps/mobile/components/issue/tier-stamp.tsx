/**
 * Minimal tier stamp for mobile run surfaces (runs list row, execution-record
 * header). The mobile counterpart of the web `TierBadge` (M-999): it shows the
 * run's read-time tier name only as one muted label.
 *
 * Renders nothing when the run carries neither a tier nor a model stamp — a
 * plain-agent run stays exactly as it was.
 */
import { View } from "react-native";
import { Ionicons } from "@expo/vector-icons";
import { useColorScheme } from "nativewind";
import type { AgentTask } from "@multica/core/types";
import { Text } from "@/components/ui/text";
import { runTierLabel } from "@/lib/run-tier-label";
import { THEME } from "@/lib/theme";
import { cn } from "@/lib/utils";

interface Props {
  task: AgentTask;
  className?: string;
}

export function TierStamp({ task, className }: Props) {
  const { colorScheme } = useColorScheme();
  const theme = THEME[colorScheme === "dark" ? "dark" : "light"];
  const label = runTierLabel(task);
  if (label.text === null) return null;
  // M-999: minimal single-label stamp; parked state stays out of the row chip.
  const text = label.text;

  return (
    <View
      className={cn("flex-row items-center gap-1", className)}
      accessible
      accessibilityLabel={label.text}
    >
      <Ionicons name="layers-outline" size={12} color={theme.mutedForeground} />
      <Text className="shrink text-xs text-muted-foreground" numberOfLines={1}>
        {text}
      </Text>
    </View>
  );
}
