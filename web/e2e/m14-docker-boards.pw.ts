import { walkBoards } from "./board-walk"

// The boards of Docker's firewall backend.
walkBoards({ name: "m14-docker", boards: ["iptables", "nftables", "card", "guide", "others"], now: "2026-12-24T10:00:00Z" })
