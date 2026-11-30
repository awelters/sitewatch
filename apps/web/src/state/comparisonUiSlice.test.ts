import { describe, expect, it } from "vite-plus/test";
import {
  comparisonUiReducer,
  panelViewChanged,
  sceneSelected,
  selectionCleared,
  siteOpened,
} from "./comparisonUiSlice";
import { createAppStore } from "./store";

describe("comparison UI slice", () => {
  it("holds only ids and the panel choice", () => {
    const store = createAppStore();
    expect(Object.keys(store.getState())).toEqual(["comparisonUi"]);
    expect(Object.keys(store.getState().comparisonUi).sort()).toEqual([
      "afterSceneId",
      "beforeSceneId",
      "panelView",
      "siteId",
    ]);
  });

  it("starts clean when another site is opened but keeps picks when the same one is reopened", () => {
    let state = comparisonUiReducer(undefined, siteOpened("site-1"));
    state = comparisonUiReducer(state, sceneSelected({ role: "before", sceneId: "a" }));
    state = comparisonUiReducer(state, siteOpened("site-1"));
    expect(state.beforeSceneId).toBe("a");
    state = comparisonUiReducer(state, siteOpened("site-2"));
    expect(state).toMatchObject({ siteId: "site-2", beforeSceneId: null, afterSceneId: null });
  });

  it("toggles a pick, clears both, and remembers the panel choice", () => {
    let state = comparisonUiReducer(undefined, sceneSelected({ role: "after", sceneId: "b" }));
    expect(state.afterSceneId).toBe("b");
    state = comparisonUiReducer(state, sceneSelected({ role: "after", sceneId: "b" }));
    expect(state.afterSceneId).toBeNull();
    state = comparisonUiReducer(state, sceneSelected({ role: "before", sceneId: "a" }));
    state = comparisonUiReducer(state, panelViewChanged("after"));
    state = comparisonUiReducer(state, selectionCleared());
    expect(state).toMatchObject({ beforeSceneId: null, afterSceneId: null, panelView: "after" });
  });
});
