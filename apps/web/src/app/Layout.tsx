import AppBar from "@mui/material/AppBar";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Container from "@mui/material/Container";
import Toolbar from "@mui/material/Toolbar";
import Typography from "@mui/material/Typography";
import { useEffect, useRef } from "react";
import { Link as RouterLink, Outlet, useLocation } from "react-router";
import { dataModeLabel } from "../lib/dataMode";
import { useConfig } from "./config";

export function Layout() {
  const { dataMode } = useConfig();
  const { pathname } = useLocation();
  const main = useRef<HTMLElement>(null);
  const first = useRef(true);

  // Move focus to the content after in-app navigation so keyboard and screen reader users land on it.
  useEffect(() => {
    if (first.current) first.current = false;
    else main.current?.focus();
  }, [pathname]);

  return (
    <>
      <Box
        component="a"
        href="#main"
        sx={{
          position: "absolute",
          left: -9999,
          "&:focus": { left: 8, top: 8, zIndex: 2000, bgcolor: "background.paper", p: 1 },
        }}
      >
        Skip to main content
      </Box>
      <AppBar position="static" component="header">
        <Toolbar sx={{ gap: 2, flexWrap: "wrap" }}>
          <Typography variant="h6" component="span" sx={{ flexGrow: 1 }}>
            SiteWatch
          </Typography>
          <nav aria-label="Main">
            <Button color="inherit" component={RouterLink} to="/sites">
              Sites
            </Button>
            <Button color="inherit" component={RouterLink} to="/sites/new">
              Create site
            </Button>
          </nav>
        </Toolbar>
      </AppBar>
      <Box
        role="region"
        aria-label="Data mode"
        data-testid="data-mode-label"
        data-data-mode={dataMode}
        sx={{
          bgcolor: dataMode === "synthetic_demo" ? "warning.light" : "info.light",
          px: 2,
          py: 0.75,
        }}
      >
        <Typography variant="body2" sx={{ fontWeight: 600 }}>
          Data mode: {dataModeLabel(dataMode)}
        </Typography>
      </Box>
      <Container
        component="main"
        id="main"
        tabIndex={-1}
        ref={main}
        maxWidth="lg"
        sx={{ py: 3, outline: "none" }}
      >
        <Outlet />
      </Container>
    </>
  );
}
