// MMX seam (M-1361): directory lookups shared by every useActorName consumer.
// An index is built once per array reference, on first lookup. Directory arrays
// come from the query cache and are never mutated in place.
function createIndex<K extends string>(key: K) {
  const cache = new WeakMap<object, ReadonlyMap<string, unknown>>();
  return <T extends Record<K, string>>(list: readonly T[]): ReadonlyMap<string, T> => {
    let index = cache.get(list) as ReadonlyMap<string, T> | undefined;
    if (!index) {
      index = new Map(list.map((item) => [item[key], item]));
      cache.set(list, index);
    }
    return index;
  };
}

export const byId = createIndex("id");
export const byUserId = createIndex("user_id");
