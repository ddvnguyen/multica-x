import "./styles.css";
import { createRoot } from "react-dom/client";
import { App } from "./app";
import { installNetwork, loadBoot } from "./bridge";
import { installImageBridge } from "./image-bridge";

// Before anything renders: the app's first queries and its realtime socket must
// go through the host, and its dialogs must portal into a container this
// document owns.
installNetwork();
installImageBridge();

const container = document.getElementById("root");
if (container === null) throw new Error("missing #root");

const portal = document.createElement("div");
portal.id = "multica-portal";
document.body.appendChild(portal);

void loadBoot().then((boot) => {
  createRoot(container).render(<App initial={boot} />);
});
