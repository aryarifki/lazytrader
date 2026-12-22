import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { addCollection } from "@iconify/react";
import phIcons from "./lib/phIcons";
import "./styles/globals.css";
import App from "./App";

// Daftarkan ikon ph: dari bundle lokal agar tidak fetch ke api.iconify.design saat runtime.
addCollection(phIcons);

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <App />
  </StrictMode>
);
