import "./styles.css";
import { createRoot } from "react-dom/client";
import { SidebarApp } from "./sidebar-app";
import { installNetwork, loadBoot, post } from "./bridge";
import { installImageBridge } from "./image-bridge";
import { applyCompactDensityOnce } from "./compact-density";

// Before anything renders: the side bar's queries and its realtime socket go
// through the host like every panel's, and its dialogs portal into a
// container this document owns.
installNetwork();
installImageBridge();
applyCompactDensityOnce();
const container = document.getElementById("root");
if (container === null) throw new Error("missing #root");

const portal = document.createElement("div");
portal.id = "multica-portal";
document.body.appendChild(portal);

void loadBoot().then((boot) => {
  if (boot.sidebar === undefined) {
    // The host serves this entry only with a sidebar boot; without one the
    // document has nothing to show, so ask for the right payload instead of
    // mounting a panel on an area-less state.
    post({ kind: "sidebar-reload" });
    return;
  }
  createRoot(container).render(<SidebarApp initial={boot} />);
});
