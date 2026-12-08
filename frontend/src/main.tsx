import { MotionConfig } from "motion/react";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "./styles.css";
import { MainApp } from "./main/MainApp";
import { ColabStudioWindow } from "./main/ColabStudioWindow";

const isColabStudio = new URLSearchParams(location.search).get("view") === "colab";

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <MotionConfig reducedMotion="user">
      {isColabStudio ? <ColabStudioWindow /> : <MainApp />}
    </MotionConfig>
  </StrictMode>,
);
