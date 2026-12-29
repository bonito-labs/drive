import { createContext, useContext } from "./html.js";

/** What waits for a person in the open drive, looked up once for the sidebar, the files and the list of it all. */
export const Needs = createContext({ holds: [], drafts: [], copies: [], count: 0 });
export const useSharedNeeds = () => useContext(Needs);
