import { createSlice, type PayloadAction } from "@reduxjs/toolkit";

/**
 * Shared, serializable comparison-workflow UI state only. Server entities (scenes, sites, jobs)
 * live in TanStack Query; this slice keeps just the identifiers the user picked and the panel
 * choice that the results view and its controls share.
 */
export type PanelView = "both" | "before" | "after";
export type SceneRole = "before" | "after";

export interface ComparisonUiState {
  siteId: string | null;
  beforeSceneId: string | null;
  afterSceneId: string | null;
  panelView: PanelView;
}

const initialState: ComparisonUiState = {
  siteId: null,
  beforeSceneId: null,
  afterSceneId: null,
  panelView: "both",
};

const slice = createSlice({
  name: "comparisonUi",
  initialState,
  reducers: {
    // Selections belong to one site; opening another site starts clean.
    siteOpened(state, action: PayloadAction<string>) {
      if (state.siteId !== action.payload) {
        state.siteId = action.payload;
        state.beforeSceneId = null;
        state.afterSceneId = null;
      }
    },
    sceneSelected(state, action: PayloadAction<{ role: SceneRole; sceneId: string }>) {
      const { role, sceneId } = action.payload;
      const key = role === "before" ? "beforeSceneId" : "afterSceneId";
      state[key] = state[key] === sceneId ? null : sceneId;
    },
    selectionCleared(state) {
      state.beforeSceneId = null;
      state.afterSceneId = null;
    },
    panelViewChanged(state, action: PayloadAction<PanelView>) {
      state.panelView = action.payload;
    },
  },
});

export const { siteOpened, sceneSelected, selectionCleared, panelViewChanged } = slice.actions;
export const comparisonUiReducer = slice.reducer;
