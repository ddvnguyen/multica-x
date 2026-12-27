import { mmxAskPlanMethods, type MmxAskPlanMethods } from "./ask-plan";
import { mmxDecisionsMethods, type MmxDecisionsMethods } from "./decisions";
import { mmxMemoryMethods, type MmxMemoryMethods } from "./memory";
import { mmxRuntimesMethods, type MmxRuntimesMethods } from "./runtimes";
import { mmxTiersMethods, type MmxTiersMethods } from "./tiers";
import { attachMethods } from "./transport";

export type { MmxApiRequestInit, MmxApiTransport } from "./transport";
export type { MmxAskPlanMethods } from "./ask-plan";
export type { MmxDecisionsMethods } from "./decisions";
export type { MmxMemoryMethods } from "./memory";
export type { MmxRuntimesMethods } from "./runtimes";
export type { MmxTiersMethods } from "./tiers";

export interface MmxApiMethods
  extends MmxAskPlanMethods,
    MmxDecisionsMethods,
    MmxMemoryMethods,
    MmxRuntimesMethods,
    MmxTiersMethods {}

export function attachMmxApi<
  TArgs extends unknown[],
  TInstance extends object,
>(
  Ctor: new (...args: TArgs) => TInstance,
): new (...args: TArgs) => TInstance & MmxApiMethods {
  attachMethods(
    Ctor.prototype,
    mmxDecisionsMethods,
    mmxRuntimesMethods,
    mmxMemoryMethods,
    mmxAskPlanMethods,
    mmxTiersMethods,
  );
  return Ctor as new (...args: TArgs) => TInstance & MmxApiMethods;
}
