import {
  createComparison,
  getJob,
  listSites,
  searchSiteScenes,
  type Job,
  type Scene,
} from "../generated/api";

/** Creates a comparison through the generated client against the mock backend (test setup only). */
export async function createComparisonFor(
  siteName: string,
  key: string,
  pair: { before: string; after: string } = {
    before: "synthetic-scene-0002",
    after: "synthetic-scene-0005",
  },
) {
  const sites = await listSites({ limit: 100 });
  const site = (sites.data as { items: { id: string; name: string }[] }).items.find(
    (s) => s.name === siteName,
  );
  if (!site) throw new Error(`no seeded site named ${siteName}`);
  const search = await searchSiteScenes(site.id, {
    startTime: "2022-05-01T00:00:00Z",
    endTime: "2022-10-31T23:59:59Z",
  });
  const scenes = (search.data as { items: Scene[] }).items;
  const before = scenes.find((s) => s.itemId === pair.before)!;
  const after = scenes.find((s) => s.itemId === pair.after)!;
  const accepted = await createComparison(
    { siteId: site.id, beforeSceneId: before.id, afterSceneId: after.id },
    { headers: { "Idempotency-Key": key } },
  );
  return {
    site,
    scenes,
    accepted: accepted.data as { comparisonId: string; jobId: string; state: string },
  };
}

export async function jobStates(jobId: string, polls: number): Promise<Job[]> {
  const views: Job[] = [];
  for (let i = 0; i < polls; i += 1) views.push((await getJob(jobId)).data as Job);
  return views;
}
