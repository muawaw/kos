(function () {
  "use strict";

  // Console-only API/error logger so diagnostics stay in browser DevTools, never server disk.
  function logAPI(method, url, status, ok, errMsg) {
    if (ok) {
      console.info("[API]", method, url, status);
    } else {
      console.error("[API]", method, url, status, errMsg || "request failed");
    }
  }

  window.addEventListener("error", function (ev) {
    console.error("[UI Error]", ev.message, ev.filename + ":" + ev.lineno);
  });
  window.addEventListener("unhandledrejection", function (ev) {
    console.error("[UI Promise]", ev.reason);
  });

  function friendlyHTTPError(status, fallback) {
    if (status === 401) return "Sesi login habis atau autentikasi gagal. Silakan coba lagi.";
    if (status === 403) return "Akses ditolak: akun ini tidak punya izin untuk aksi tersebut.";
    if (status === 404) return "Data tidak ditemukan.";
    if (status === 429) return "Terlalu banyak percobaan. Tunggu sebentar lalu coba lagi.";
    if (status >= 500) return "Terjadi gangguan di server (HTTP " + status + "). Coba lagi sebentar.";
    return fallback || ("Permintaan gagal (HTTP " + status + "). Coba lagi ya.");
  }

  // Safe HTTP response parser so non-JSON or 5xx HTML pages never leak raw markup into alerts.
  function parseResponse(res) {
    return res.text().then(function (txt) {
      var body = {};
      try {
        body = txt ? JSON.parse(txt) : {};
      } catch (_) {
        var clean = (txt || "").trim();
        var looksHTML = clean.charAt(0) === "<";
        body = { error: (!looksHTML && clean) ? clean : friendlyHTTPError(res.status) };
      }
      if (!res.ok && !body.error) {
        body.error = friendlyHTTPError(res.status);
      }
      return { ok: res.ok, status: res.status, body: body };
    });
  }

  // Show error inside an open <dialog> so it is never hidden behind the modal backdrop.
  function showDialogError(dlg, msg) {
    if (!dlg) return false;
    var box = dlg.querySelector("[data-dialog-error]");
    if (!box) {
      box = document.createElement("div");
      box.className = "alert alert--error";
      box.setAttribute("data-dialog-error", "");
      box.setAttribute("role", "alert");
      var h = dlg.querySelector("h2");
      if (h && h.nextSibling) {
        dlg.insertBefore(box, h.nextSibling);
      } else {
        dlg.prepend(box);
      }
    }
    box.textContent = msg;
    box.classList.remove("hidden");
    box.scrollIntoView({ behavior: "smooth", block: "nearest" });
    return true;
  }

  function clearDialogError(dlg) {
    if (!dlg) return;
    var box = dlg.querySelector("[data-dialog-error]");
    if (box) {
      box.textContent = "";
      box.classList.add("hidden");
    }
  }

  function getActivePlace(el) {
    if (el) {
      var dp = el.getAttribute("data-place");
      if (dp) return dp;
    }
    var container = document.querySelector("[data-active-place]");
    if (container) {
      var ap = container.getAttribute("data-active-place");
      if (ap) return ap;
    }
    return new URLSearchParams(window.location.search).get("place") || "";
  }

  function setFormLoading(form, isLoading) {
    if (!form) return;
    var btn = form.querySelector('button[type="submit"]');
    if (!btn) return;
    if (isLoading) {
      if (!btn.dataset.origText) btn.dataset.origText = btn.textContent;
      btn.disabled = true;
      btn.textContent = "Memproses...";
    } else {
      btn.disabled = false;
      if (btn.dataset.origText) btn.textContent = btn.dataset.origText;
    }
  }

  // Register lightweight service worker for PWA installability.
  if ("serviceWorker" in navigator) {
    window.addEventListener("load", function () {
      navigator.serviceWorker.register("/sw.js").catch(function () {});
    });
  }

  // Screen 1: Filter tabs on main room grid.
  var filterBar = document.querySelector("[data-filter-bar]");
  if (filterBar) {
    var tabs = filterBar.querySelectorAll("[data-filter]");
    var cards = document.querySelectorAll("[data-room-card]");
    var emptyMsg = document.getElementById("filter-empty");

    tabs.forEach(function (tab) {
      tab.addEventListener("click", function () {
        var target = tab.getAttribute("data-filter");
        tabs.forEach(function (t) {
          t.setAttribute("aria-pressed", t === tab ? "true" : "false");
        });
        var visible = 0;
        cards.forEach(function (card) {
          var status = card.getAttribute("data-status");
          var isPending = card.getAttribute("data-pending") === "true";
          var show = target === "all" || (target === "pending" ? isPending : status === target);
          card.classList.toggle("hidden", !show);
          if (show) visible++;
        });
        if (emptyMsg) {
          emptyMsg.classList.toggle("hidden", visible > 0);
        }
      });
    });
  }

  // Screen 2: Unified tenant payment portal (place + room selector + QRIS / Bank Transfer / Cash).
  var payForm = document.getElementById("pay-form");
  if (payForm) {
    var placeSlug = getActivePlace(payForm);
    var roomSelect = document.getElementById("room-select");
    var selectedPriceEl = document.getElementById("selected-price");
    var prorateNotice = document.getElementById("prorate-notice");
    var roomPaidNotice = document.getElementById("room-paid-notice");
    var payFields = document.getElementById("pay-fields");
    var phoneInput = document.getElementById("phone");
    var phoneError = document.getElementById("phone-error");
    var submitBtn = document.getElementById("pay-submit");
    var errBox = document.getElementById("pay-error");
    var bankPanel = document.getElementById("panel-bank-info");
    var cashPanel = document.getElementById("panel-cash-info");
    var uploadPanel = document.getElementById("panel-upload");
    var uploadLabel = document.getElementById("upload-label");
    var fileInput = document.getElementById("proof-file");
    var previewImg = document.getElementById("proof-preview");
    var stateA = document.getElementById("state-verify");
    var stateB = document.getElementById("state-qris");
    var stateProofSent = document.getElementById("state-proof-sent");
    var proofSentMsg = document.getElementById("proof-sent-msg");
    var stateC = document.getElementById("state-paid");
    var qrImg = document.getElementById("qris-img");
    var qrisBadge = document.getElementById("qris-badge");
    var downloadLink = document.getElementById("qris-download");
    var pollTimer = null;

    function getSelectedMethod() {
      var checked = payForm.querySelector('input[name="pay_method"]:checked');
      return checked ? checked.value : "qris";
    }

    function syncRoomUI() {
      if (!roomSelect) return;
      var opt = roomSelect.options[roomSelect.selectedIndex];
      if (!opt) return;
      if (selectedPriceEl) selectedPriceEl.textContent = opt.getAttribute("data-price-fmt") || "";
      if (prorateNotice) {
        var isProrated = opt.getAttribute("data-prorated") === "true";
        if (isProrated) {
          var days = opt.getAttribute("data-prorate-days") || "";
          var daily = opt.getAttribute("data-daily-rate-fmt") || "";
          var monthly = opt.getAttribute("data-monthly-price-fmt") || "";
          prorateNotice.innerHTML =
            "<strong>Tarif Harian (Prorata &lt; 30 Hari):</strong> " +
            days + " hari \u00d7 " + daily + "/hari (dari harga bulanan " + monthly + " / 30). Bulan berikutnya kembali ke tarif bulanan penuh.";
          prorateNotice.classList.remove("hidden");
        } else {
          prorateNotice.textContent = "";
          prorateNotice.classList.add("hidden");
        }
      }
      var isPaid = opt.getAttribute("data-paid") === "true";
      if (roomPaidNotice) roomPaidNotice.classList.toggle("hidden", !isPaid);
      if (payFields) payFields.classList.toggle("hidden", isPaid);
      errBox.classList.add("hidden");
    }

    function syncMethodUI() {
      var method = getSelectedMethod();
      bankPanel.classList.toggle("hidden", method !== "bank_transfer");
      cashPanel.classList.toggle("hidden", method !== "cash");
      uploadPanel.classList.toggle("hidden", method === "qris");
      if (method === "qris") {
        submitBtn.textContent = "Lanjut Bayar QRIS";
      } else if (method === "bank_transfer") {
        uploadLabel.textContent = "Upload Screenshot Bukti Transfer";
        submitBtn.textContent = "Kirim Bukti Transfer";
      } else {
        uploadLabel.textContent = "Upload Foto Penyerahan Uang ke PIC";
        submitBtn.textContent = "Kirim Foto Pembayaran Tunai";
      }
      errBox.classList.add("hidden");
    }

    if (roomSelect) roomSelect.addEventListener("change", syncRoomUI);
    payForm.querySelectorAll('input[name="pay_method"]').forEach(function (r) {
      r.addEventListener("change", syncMethodUI);
    });
    if (fileInput && previewImg) {
      fileInput.addEventListener("change", function () {
        var f = fileInput.files && fileInput.files[0];
        if (!f) {
          previewImg.classList.add("hidden");
          return;
        }
        previewImg.src = URL.createObjectURL(f);
        previewImg.classList.remove("hidden");
      });
    }
    syncRoomUI();
    syncMethodUI();

    function clearPayErrors() {
      errBox.textContent = "";
      errBox.classList.add("hidden");
      if (phoneError) {
        phoneError.textContent = "";
        phoneError.classList.add("hidden");
      }
      if (phoneInput) {
        phoneInput.classList.remove("input--invalid");
        phoneInput.removeAttribute("aria-invalid");
      }
    }

    function showError(msg, isPhoneIssue) {
      errBox.textContent = msg;
      errBox.classList.remove("hidden");
      if (isPhoneIssue && phoneInput) {
        phoneInput.classList.add("input--invalid");
        phoneInput.setAttribute("aria-invalid", "true");
        if (phoneError) {
          phoneError.textContent = msg;
          phoneError.classList.remove("hidden");
        }
        phoneInput.scrollIntoView({ behavior: "smooth", block: "center" });
        phoneInput.focus();
      } else {
        errBox.scrollIntoView({ behavior: "smooth", block: "center" });
      }
    }

    if (phoneInput) {
      phoneInput.addEventListener("input", clearPayErrors);
    }

    function startPolling(roomNumber) {
      if (pollTimer) clearInterval(pollTimer);
      pollTimer = setInterval(function () {
        fetch("/api/" + encodeURIComponent(placeSlug) + "/bayar/" + encodeURIComponent(roomNumber) + "/status", {
          headers: { "Accept": "application/json" }
        })
          .then(function (r) { return r.ok ? r.json() : null; })
          .then(function (data) {
            if (data && data.status === "PAID") {
              clearInterval(pollTimer);
              stateB.classList.add("hidden");
              stateC.classList.remove("hidden");
            }
          })
          .catch(function () {});
      }, 4000);
    }

    var qrisTimerEl = document.getElementById("qris-timer");
    var qrisFeeBox = document.getElementById("qris-fee-breakdown");
    var qrisActiveBlock = document.getElementById("qris-active-block");
    var qrisExpiredBlock = document.getElementById("qris-expired-block");
    var regenQRBtn = document.getElementById("btn-regenerate-qris");
    var revealBankBtn = document.getElementById("btn-reveal-bank");
    var bankLockedView = document.getElementById("bank-locked-view");
    var bankRevealedView = document.getElementById("bank-revealed-view");
    var bankRevealedLine = document.getElementById("bank-revealed-line");
    var bankRevealedHolder = document.getElementById("bank-revealed-holder");
    var countdownTimer = null;

    function fmtIDR(n) {
      return "Rp " + Number(n || 0).toLocaleString("id-ID");
    }

    function startQRISCountdown(expiresISO, serverNowISO) {
      if (countdownTimer) clearInterval(countdownTimer);
      var expMs = Date.parse(expiresISO);
      var srvMs = Date.parse(serverNowISO) || Date.now();
      var skewMs = Date.now() - srvMs;

      function tick() {
        var remainingSec = Math.floor((expMs - (Date.now() - skewMs)) / 1000);
        if (remainingSec <= 0) {
          clearInterval(countdownTimer);
          if (pollTimer) clearInterval(pollTimer);
          if (qrisTimerEl) qrisTimerEl.textContent = "Kedaluwarsa";
          if (qrisActiveBlock) qrisActiveBlock.classList.add("hidden");
          if (qrisExpiredBlock) qrisExpiredBlock.classList.remove("hidden");
          if (qrImg) qrImg.src = "";
          return;
        }
        var mins = Math.floor(remainingSec / 60);
        var secs = remainingSec % 60;
        if (qrisTimerEl) {
          qrisTimerEl.textContent = "Berlaku " + String(mins).padStart(2, "0") + ":" + String(secs).padStart(2, "0");
        }
      }
      tick();
      countdownTimer = setInterval(tick, 1000);
    }

    if (regenQRBtn) {
      regenQRBtn.addEventListener("click", function () {
        if (qrisExpiredBlock) qrisExpiredBlock.classList.add("hidden");
        if (qrisActiveBlock) qrisActiveBlock.classList.remove("hidden");
        stateB.classList.add("hidden");
        stateA.classList.remove("hidden");
        payForm.requestSubmit();
      });
    }

    var copySandboxQRBtn = document.getElementById("btn-copy-sandbox-qr");
    if (copySandboxQRBtn) {
      copySandboxQRBtn.addEventListener("click", function () {
        var inp = document.getElementById("sandbox-qr-url");
        var st = document.getElementById("sandbox-copy-status");
        if (!inp || !inp.value) return;
        inp.select();
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(inp.value).then(function () {
            if (st) st.textContent = "URL disalin.";
          });
        } else if (st) {
          st.textContent = "Teks dipilih, tekan Ctrl+C.";
        }
      });
    }

    if (revealBankBtn) {
      revealBankBtn.addEventListener("click", function () {
        clearPayErrors();
        var roomNumber = roomSelect ? roomSelect.value : "";
        var phone = (phoneInput.value || "").trim();
        if (!phone) {
          showError("Masukkan nomor HP kamu dulu untuk melihat rekening tujuan.", true);
          return;
        }
        revealBankBtn.disabled = true;
        revealBankBtn.textContent = "Memverifikasi nomor HP...";
        fetch("/api/" + encodeURIComponent(placeSlug) + "/bayar/" + encodeURIComponent(roomNumber) + "/bank-info", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ phone: phone })
        })
          .then(parseResponse)
          .then(function (result) {
            if (!result.ok) {
              showError(result.body.error || "Gagal memuat rekening tujuan.", result.status === 401);
              return;
            }
            if (bankRevealedLine) {
              bankRevealedLine.textContent = result.body.bank_name + " · " + result.body.account_number;
            }
            if (bankRevealedHolder) {
              bankRevealedHolder.textContent = "a.n. " + result.body.account_holder;
            }
            if (bankLockedView) bankLockedView.classList.add("hidden");
            if (bankRevealedView) bankRevealedView.classList.remove("hidden");
          })
          .catch(function () {
            showError("Koneksi terputus. Coba lagi ya.", false);
          })
          .finally(function () {
            revealBankBtn.disabled = false;
            revealBankBtn.textContent = "Verifikasi No. HP & Lihat Rekening";
          });
      });
    }

    payForm.addEventListener("submit", function (e) {
      e.preventDefault();
      clearPayErrors();
      var roomNumber = roomSelect ? roomSelect.value : "";
      var phone = (phoneInput.value || "").trim();
      var method = getSelectedMethod();

      if (!roomNumber) {
        showError("Pilih nomor kamar dulu ya.", false);
        return;
      }
      if (!phone) {
        showError("Masukkan nomor HP kamu dulu ya.", true);
        return;
      }

      if (method === "qris") {
        submitBtn.disabled = true;
        submitBtn.textContent = "Menyiapkan QRIS...";

        fetch("/api/" + encodeURIComponent(placeSlug) + "/bayar/" + encodeURIComponent(roomNumber) + "/qris", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ phone: phone })
        })
          .then(parseResponse)
          .then(function (result) {
            if (!result.ok) {
              var isPhoneErr = result.status === 401;
              showError(result.body.error || "Gagal membuat QRIS. Coba lagi sebentar.", isPhoneErr);
              return;
            }
            if (result.body.status === "PAID") {
              stateA.classList.add("hidden");
              stateC.classList.remove("hidden");
              return;
            }
            if (qrisBadge) {
              qrisBadge.textContent = "Kamar " + roomNumber + " · " + fmtIDR(result.body.total_amount_idr);
            }
            if (qrisFeeBox) {
              qrisFeeBox.textContent =
                "Tagihan Kos: " + fmtIDR(result.body.base_amount_idr) +
                " + Biaya Admin QRIS: " + fmtIDR(result.body.admin_fee_idr) +
                " = Total: " + fmtIDR(result.body.total_amount_idr);
            }
            if (qrisActiveBlock) qrisActiveBlock.classList.remove("hidden");
            if (qrisExpiredBlock) qrisExpiredBlock.classList.add("hidden");
            qrImg.src = result.body.qr_image_data_url;
            downloadLink.href = result.body.qr_image_data_url;
            downloadLink.download = "QRIS-Kamar-" + roomNumber + ".png";
            var sandboxBox = document.getElementById("sandbox-qris-helper");
            var sandboxUrlInput = document.getElementById("sandbox-qr-url");
            var sandboxSimLink = document.getElementById("sandbox-simulator-link");
            var sandboxCopyStatus = document.getElementById("sandbox-copy-status");
            if (sandboxBox && sandboxUrlInput) {
              if (result.body.sandbox_qr_url) {
                sandboxUrlInput.value = result.body.sandbox_qr_url;
                if (sandboxSimLink && result.body.sandbox_simulator_url) {
                  sandboxSimLink.href = result.body.sandbox_simulator_url;
                }
                if (sandboxCopyStatus) sandboxCopyStatus.textContent = "";
                sandboxBox.classList.remove("hidden");
              } else {
                sandboxUrlInput.value = "";
                sandboxBox.classList.add("hidden");
              }
            }
            stateA.classList.add("hidden");
            stateB.classList.remove("hidden");
            startPolling(roomNumber);
            if (result.body.expires_at) {
              startQRISCountdown(result.body.expires_at, result.body.server_now);
            }
          })
          .catch(function () {
            showError("Koneksi terputus. Cek internet kamu lalu coba lagi.", false);
          })
          .finally(function () {
            submitBtn.disabled = false;
            syncMethodUI();
          });
        return;
      }

      // Bank transfer or cash proof upload (multipart).
      var file = fileInput && fileInput.files && fileInput.files[0];
      if (!file) {
        showError("Upload foto bukti pembayaran dulu ya.", false);
        return;
      }

      var fd = new FormData();
      fd.append("phone", phone);
      fd.append("method", method);
      fd.append("proof_image", file);

      submitBtn.disabled = true;
      submitBtn.textContent = "Mengunggah & mengompres foto...";

      fetch("/api/" + encodeURIComponent(placeSlug) + "/bayar/" + encodeURIComponent(roomNumber) + "/proof", {
        method: "POST",
        body: fd
      })
        .then(parseResponse)
        .then(function (result) {
          if (!result.ok) {
            var isPhoneErr = result.status === 401;
            showError(result.body.error || "Gagal mengirim bukti pembayaran.", isPhoneErr);
            return;
          }
          if (result.body.status === "PAID") {
            stateA.classList.add("hidden");
            stateC.classList.remove("hidden");
            return;
          }
          if (proofSentMsg) proofSentMsg.textContent = result.body.message || "Bukti pembayaran diterima.";
          stateA.classList.add("hidden");
          stateProofSent.classList.remove("hidden");
        })
        .catch(function () {
          showError("Koneksi terputus. Cek internet kamu lalu coba lagi.", false);
        })
        .finally(function () {
          submitBtn.disabled = false;
          syncMethodUI();
        });
    });
  }

  // Shared dialog close (button, backdrop click, native Escape) + error reset.
  function bindDialogClose(dlg) {
    if (!dlg) return;
    dlg.querySelectorAll("[data-close-dialog]").forEach(function (btn) {
      btn.addEventListener("click", function () { dlg.close(); });
    });
    dlg.addEventListener("click", function (e) {
      if (e.target === dlg) dlg.close();
    });
    dlg.addEventListener("close", function () {
      clearDialogError(dlg);
    });
  }

  function makeNotice(el) {
    return function (msg, isError) {
      if (!el) return;
      el.textContent = msg;
      el.className = "alert " + (isError ? "alert--error" : "alert--success");
      el.classList.remove("hidden");
      el.scrollIntoView({ behavior: "smooth", block: "nearest" });
    };
  }

  var showVerifyNotice = makeNotice(document.getElementById("verify-notice"));
  var invoiceCheckForm = document.getElementById("form-invoice-check");
  if (invoiceCheckForm) {
    var invoiceCheckInput = document.getElementById("invoice-check-input");
    var invoiceCheckSubmit = document.getElementById("invoice-check-submit");
    var invoiceCheckResult = document.getElementById("invoice-check-result");
    invoiceCheckForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var val = (invoiceCheckInput.value || "").trim();
      if (!val) {
        invoiceCheckResult.classList.add("hidden");
        return;
      }
      invoiceCheckSubmit.disabled = true;
      invoiceCheckSubmit.textContent = "Mengecek...";
      fetch("/api/atur/invoice-check?invoice_id=" + encodeURIComponent(val), { method: "GET" })
        .then(parseResponse)
        .then(function (res) {
          logAPI("GET", "/api/atur/invoice-check", res.status, res.ok, res.body.error);
          invoiceCheckResult.textContent = "";
          if (!res.ok) {
            var errEl = document.createElement("span");
            errEl.className = "badge badge--unpaid";
            errEl.textContent = res.body.error || friendlyHTTPError(res.status);
            invoiceCheckResult.appendChild(errEl);
            invoiceCheckResult.classList.remove("hidden");
            return;
          }
          var badge = document.createElement("span");
          if (res.body && res.body.match === true) {
            badge.className = "badge badge--paid";
            badge.textContent = "MATCH - Invoice terdaftar & lunas";
          } else {
            badge.className = "badge badge--unpaid";
            badge.textContent = "NO MATCH - Nomor invoice tidak ditemukan";
          }
          invoiceCheckResult.appendChild(badge);
          invoiceCheckResult.classList.remove("hidden");
        })
        .catch(function () {
          invoiceCheckResult.textContent = "";
          var errEl = document.createElement("span");
          errEl.className = "badge badge--unpaid";
          errEl.textContent = "Gagal terhubung ke server. Coba lagi.";
          invoiceCheckResult.appendChild(errEl);
          invoiceCheckResult.classList.remove("hidden");
        })
        .finally(function () {
          invoiceCheckSubmit.disabled = false;
          invoiceCheckSubmit.textContent = "Cek";
        });
    });
  }
  var showAdminNotice = makeNotice(document.getElementById("admin-notice"));
  var showUserNotice = makeNotice(document.getElementById("user-notice"));
  var showBankNotice = makeNotice(document.getElementById("bank-notice"));
  var showPlaceNotice = makeNotice(document.getElementById("place-notice"));

  function postJSON(url, payload, opts) {
    opts = opts || {};
    var dialog = opts.dialog || null;
    var form = opts.form || (dialog ? dialog.querySelector("form") : null);
    var notice = opts.notice || showAdminNotice;
    clearDialogError(dialog);
    setFormLoading(form, true);
    return fetch(url, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
    })
      .then(parseResponse)
      .then(function (res) {
        logAPI("POST", url, res.status, res.ok, res.body.error);
        if (!res.ok) {
          var msg = res.body.error || opts.fallbackError || friendlyHTTPError(res.status);
          if (!showDialogError(dialog, msg)) notice(msg, true);
          return false;
        }
        if (dialog) dialog.close();
        if (typeof opts.onSuccess === "function") {
          opts.onSuccess(res.body);
        } else {
          window.location.reload();
        }
        return true;
      })
      .catch(function (err) {
        logAPI("POST", url, 0, false, err && err.message);
        var msg = "Koneksi terputus atau server tidak merespons. Cek internet lalu coba lagi.";
        if (!showDialogError(dialog, msg)) notice(msg, true);
        return false;
      })
      .finally(function () {
        setFormLoading(form, false);
      });
  }

  // Shared Admin Hamburger Menu Drawer.
  var menuDrawer = document.getElementById("admin-menu-drawer");
  bindDialogClose(menuDrawer);
  document.querySelectorAll("[data-open-menu]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!menuDrawer) return;
      btn.setAttribute("aria-expanded", "true");
      menuDrawer.showModal();
    });
  });
  if (menuDrawer) {
    menuDrawer.addEventListener("close", function () {
      document.querySelectorAll("[data-open-menu]").forEach(function (btn) {
        btn.setAttribute("aria-expanded", "false");
      });
    });
  }

  // Self-service password change (available to any authenticated user).
  var selfPassDlg = document.getElementById("dialog-self-password");
  bindDialogClose(selfPassDlg);
  var openSelfPassBtn = document.getElementById("btn-open-self-password");
  if (openSelfPassBtn && selfPassDlg) {
    openSelfPassBtn.addEventListener("click", function () {
      if (menuDrawer && menuDrawer.open) menuDrawer.close();
      var form = document.getElementById("form-self-password");
      if (form) form.reset();
      clearDialogError(selfPassDlg);
      selfPassDlg.showModal();
    });
  }
  var selfPassForm = document.getElementById("form-self-password");
  if (selfPassForm) {
    selfPassForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var cur = document.getElementById("self-current-pass").value;
      var next = document.getElementById("self-new-pass").value;
      var confirm = document.getElementById("self-confirm-pass").value;
      if (next !== confirm) {
        showDialogError(selfPassDlg, "Konfirmasi kata sandi baru tidak sama.");
        return;
      }
      var noticeFn = document.getElementById("user-notice")
        ? showUserNotice
        : (document.getElementById("place-notice") ? showPlaceNotice : showAdminNotice);
      postJSON("/api/atur/password", { current_password: cur, new_password: next }, {
        dialog: selfPassDlg,
        form: selfPassForm,
        notice: noticeFn,
        fallbackError: "Gagal mengganti kata sandi.",
        onSuccess: function () {
          noticeFn("Kata sandi berhasil diperbarui.", false);
        }
      });
    });
  }

  // Admin verification queue (image preview modal / approve / reject with note / delete proofs).
  var proofImageDlg = document.getElementById("dialog-proof-image");
  bindDialogClose(proofImageDlg);
  if (proofImageDlg) {
    proofImageDlg.addEventListener("close", function () {
      var img = document.getElementById("proof-image-full");
      if (img) img.src = "";
    });
  }
  document.querySelectorAll("[data-open-proof-image]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!proofImageDlg) return;
      var src = btn.getAttribute("data-open-proof-image") || "";
      var title = btn.getAttribute("data-proof-title") || "Bukti Pembayaran";
      var titleEl = document.getElementById("proof-image-title");
      var imgEl = document.getElementById("proof-image-full");
      var rawLink = document.getElementById("proof-image-raw-link");
      if (titleEl) titleEl.textContent = title;
      if (imgEl) imgEl.src = src;
      if (rawLink) rawLink.href = src;
      proofImageDlg.showModal();
    });
  });

  document.querySelectorAll("[data-approve-proof]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var id = parseInt(btn.getAttribute("data-approve-proof"), 10);
      btn.disabled = true;
      fetch("/api/atur/proofs/approve", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id: id })
      })
        .then(parseResponse)
        .then(function (res) {
          if (!res.ok) {
            showVerifyNotice(res.body.error || "Gagal mengonfirmasi pembayaran.", true);
            btn.disabled = false;
            return;
          }
          window.location.reload();
        })
        .catch(function () {
          showVerifyNotice("Koneksi terputus.", true);
          btn.disabled = false;
        });
    });
  });

  var rejectProofDlg = document.getElementById("dialog-reject-proof");
  var deleteProofDlg = document.getElementById("dialog-delete-proof");
  bindDialogClose(rejectProofDlg);
  bindDialogClose(deleteProofDlg);

  document.querySelectorAll("[data-open-reject-proof]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!rejectProofDlg) return;
      clearDialogError(rejectProofDlg);
      var id = btn.getAttribute("data-open-reject-proof");
      var label = btn.getAttribute("data-proof-label") || "bukti ini";
      document.getElementById("reject-proof-id").value = id;
      document.getElementById("reject-proof-note").value = "";
      document.getElementById("reject-proof-text").textContent = "Tolak bukti pembayaran untuk " + label + "?";
      rejectProofDlg.showModal();
    });
  });

  var rejectProofForm = document.getElementById("form-reject-proof");
  if (rejectProofForm) {
    rejectProofForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/proofs/reject", {
        id: parseInt(document.getElementById("reject-proof-id").value, 10),
        note: document.getElementById("reject-proof-note").value.trim()
      }, {
        dialog: rejectProofDlg,
        form: rejectProofForm,
        notice: showVerifyNotice,
        fallbackError: "Gagal menolak bukti pembayaran."
      });
    });
  }

  document.querySelectorAll("[data-open-delete-proof]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!deleteProofDlg) return;
      clearDialogError(deleteProofDlg);
      var id = btn.getAttribute("data-open-delete-proof");
      var label = btn.getAttribute("data-proof-label") || "bukti ini";
      document.getElementById("delete-proof-id").value = id;
      document.getElementById("delete-proof-text").textContent =
        "Yakin mau hapus permanen bukti pembayaran untuk " + label + "?";
      deleteProofDlg.showModal();
    });
  });

  var deleteProofForm = document.getElementById("form-delete-proof");
  if (deleteProofForm) {
    deleteProofForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/proofs/delete", {
        id: parseInt(document.getElementById("delete-proof-id").value, 10)
      }, {
        dialog: deleteProofDlg,
        form: deleteProofForm,
        notice: showVerifyNotice,
        fallbackError: "Gagal menghapus bukti pembayaran."
      });
    });
  }

  // Screen 3: Admin room, tenant, price & invoice dialogs.
  var createRoomDlg = document.getElementById("dialog-create-room");
  var editRoomDlg = document.getElementById("dialog-edit-room");
  var assignDialog = document.getElementById("dialog-assign");
  var editTenantDlg = document.getElementById("dialog-edit-tenant");
  var vacateDialog = document.getElementById("dialog-vacate");
  var priceDialog = document.getElementById("dialog-price");
  bindDialogClose(createRoomDlg);
  bindDialogClose(editRoomDlg);
  bindDialogClose(assignDialog);
  bindDialogClose(editTenantDlg);
  bindDialogClose(vacateDialog);
  bindDialogClose(priceDialog);

  function formatMoneyDigits(val) {
    var digits = String(val == null ? "" : val).replace(/\D/g, "").replace(/^0+(?=\d)/, "");
    if (!digits) return "";
    return digits.replace(/\B(?=(\d{3})+(?!\d))/g, ".");
  }

  function parseMoneyDigits(val) {
    var digits = String(val == null ? "" : val).replace(/\D/g, "");
    return digits ? parseInt(digits, 10) : 0;
  }

  document.querySelectorAll("[data-money-input]").forEach(function (input) {
    input.value = formatMoneyDigits(input.value);
    input.addEventListener("input", function () {
      var prev = input.value;
      var caret = input.selectionStart == null ? prev.length : input.selectionStart;
      var digitsBefore = prev.slice(0, caret).replace(/\D/g, "").length;
      var formatted = formatMoneyDigits(prev);
      input.value = formatted;
      if (document.activeElement === input && input.setSelectionRange) {
        var pos = 0;
        var seen = 0;
        while (pos < formatted.length && seen < digitsBefore) {
          if (/\d/.test(formatted[pos])) seen++;
          pos++;
        }
        input.setSelectionRange(pos, pos);
      }
    });
  });

  var openRoomBtn = document.getElementById("btn-open-create-room");
  if (openRoomBtn && createRoomDlg) {
    openRoomBtn.addEventListener("click", function () {
      clearDialogError(createRoomDlg);
      document.getElementById("form-create-room").reset();
      var newPriceEl = document.getElementById("new-room-price");
      if (newPriceEl) newPriceEl.value = formatMoneyDigits(newPriceEl.value || "1500000");
      document.getElementById("new-room-place").value = getActivePlace(openRoomBtn);
      createRoomDlg.showModal();
    });
  }
  var createRoomForm = document.getElementById("form-create-room");
  if (createRoomForm) {
    createRoomForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/rooms", {
        place_slug: document.getElementById("new-room-place").value,
        room_number: document.getElementById("new-room-number").value.trim(),
        floor: parseInt(document.getElementById("new-room-floor").value, 10),
        monthly_price: parseMoneyDigits(document.getElementById("new-room-price").value),
        due_day: parseInt(document.getElementById("new-room-due").value, 10)
      }, { dialog: createRoomDlg, form: createRoomForm, fallbackError: "Gagal menambah kamar." });
    });
  }

  document.querySelectorAll("[data-open-edit-room]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!editRoomDlg) return;
      clearDialogError(editRoomDlg);
      var room = btn.getAttribute("data-open-edit-room");
      document.getElementById("edit-room-title").textContent = "Edit Kamar " + room;
      document.getElementById("edit-room-place").value = getActivePlace(btn);
      document.getElementById("edit-room-old-number").value = room;
      document.getElementById("edit-room-number").value = room;
      document.getElementById("edit-room-floor").value = btn.getAttribute("data-floor") || "1";
      document.getElementById("edit-room-price").value = formatMoneyDigits(btn.getAttribute("data-price") || "");
      document.getElementById("edit-room-due").value = btn.getAttribute("data-due-day") || "5";
      editRoomDlg.showModal();
    });
  });

  var editRoomForm = document.getElementById("form-edit-room");
  if (editRoomForm) {
    editRoomForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/rooms/update", {
        place_slug: document.getElementById("edit-room-place").value,
        old_room_number: document.getElementById("edit-room-old-number").value,
        room_number: document.getElementById("edit-room-number").value.trim(),
        floor: parseInt(document.getElementById("edit-room-floor").value, 10),
        monthly_price: parseMoneyDigits(document.getElementById("edit-room-price").value),
        due_day: parseInt(document.getElementById("edit-room-due").value, 10)
      }, { dialog: editRoomDlg, form: editRoomForm, fallbackError: "Gagal mengubah data kamar." });
    });
  }

  document.querySelectorAll("[data-delete-room]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var room = btn.getAttribute("data-delete-room");
      var place = getActivePlace(btn);
      if (!window.confirm("Yakin mau hapus Kamar " + room + "?")) return;
      btn.disabled = true;
      postJSON("/api/atur/rooms/delete", { place_slug: place, room_number: room }, {
        fallbackError: "Gagal menghapus kamar."
      }).then(function (ok) {
        if (!ok) btn.disabled = false;
      });
    });
  });

  document.querySelectorAll("[data-open-assign]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!assignDialog) return;
      clearDialogError(assignDialog);
      var room = btn.getAttribute("data-open-assign");
      document.getElementById("assign-room-title").textContent = "Isi Kamar " + room;
      document.getElementById("assign-place-input").value = getActivePlace(btn);
      document.getElementById("assign-room-input").value = room;
      document.getElementById("assign-tenant-name").value = "";
      document.getElementById("assign-phone").value = "";
      var assignCheckin = document.getElementById("assign-checkin");
      if (assignCheckin) assignCheckin.value = new Date().toISOString().slice(0, 10);
      document.getElementById("assign-due-day").value = btn.getAttribute("data-due-day") || "5";
      assignDialog.showModal();
    });
  });

  var assignForm = document.getElementById("form-assign");
  if (assignForm) {
    assignForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var assignCheckin = document.getElementById("assign-checkin");
      postJSON("/api/atur/assign", {
        place_slug: document.getElementById("assign-place-input").value,
        room_number: document.getElementById("assign-room-input").value,
        tenant_name: document.getElementById("assign-tenant-name").value.trim(),
        phone: document.getElementById("assign-phone").value.trim(),
        due_day: parseInt(document.getElementById("assign-due-day").value, 10),
        check_in_date: assignCheckin ? assignCheckin.value : ""
      }, { dialog: assignDialog, form: assignForm, fallbackError: "Gagal menyimpan penghuni." });
    });
  }

  document.querySelectorAll("[data-open-edit-tenant]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!editTenantDlg) return;
      clearDialogError(editTenantDlg);
      var room = btn.getAttribute("data-open-edit-tenant");
      document.getElementById("edit-tenant-title").textContent = "Edit Penghuni Kamar " + room;
      document.getElementById("edit-tenant-place").value = getActivePlace(btn);
      document.getElementById("edit-tenant-room").value = room;
      document.getElementById("edit-tenant-name").value = btn.getAttribute("data-tenant-name") || "";
      document.getElementById("edit-tenant-due").value = btn.getAttribute("data-due-day") || "5";
      var editCheckin = document.getElementById("edit-tenant-checkin");
      if (editCheckin) editCheckin.value = btn.getAttribute("data-checkin") || "";
      document.getElementById("edit-tenant-phone").value = "";
      editTenantDlg.showModal();
    });
  });

  var editTenantForm = document.getElementById("form-edit-tenant");
  if (editTenantForm) {
    editTenantForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var editCheckin = document.getElementById("edit-tenant-checkin");
      postJSON("/api/atur/tenant/update", {
        place_slug: document.getElementById("edit-tenant-place").value,
        room_number: document.getElementById("edit-tenant-room").value,
        tenant_name: document.getElementById("edit-tenant-name").value.trim(),
        due_day: parseInt(document.getElementById("edit-tenant-due").value, 10),
        check_in_date: editCheckin ? editCheckin.value : "",
        phone: document.getElementById("edit-tenant-phone").value.trim()
      }, { dialog: editTenantDlg, form: editTenantForm, fallbackError: "Gagal mengubah data penghuni." });
    });
  }

  document.querySelectorAll("[data-open-vacate]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!vacateDialog) return;
      clearDialogError(vacateDialog);
      var room = btn.getAttribute("data-open-vacate");
      document.getElementById("vacate-place-input").value = getActivePlace(btn);
      document.getElementById("vacate-room-input").value = room;
      document.getElementById("vacate-confirm-text").textContent =
        "Yakin mau kosongkan Kamar " + room + "? Data penghuni lama bakal dihapus dari kamar ini.";
      vacateDialog.showModal();
    });
  });

  var vacateForm = document.getElementById("form-vacate");
  if (vacateForm) {
    vacateForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/vacate", {
        place_slug: document.getElementById("vacate-place-input").value,
        room_number: document.getElementById("vacate-room-input").value
      }, { dialog: vacateDialog, form: vacateForm, fallbackError: "Gagal mengosongkan kamar." });
    });
  }

  document.querySelectorAll("[data-open-price]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!priceDialog) return;
      clearDialogError(priceDialog);
      var room = btn.getAttribute("data-open-price");
      document.getElementById("price-room-title").textContent = "Ubah Harga Kamar " + room;
      document.getElementById("price-place-input").value = getActivePlace(btn);
      document.getElementById("price-room-input").value = room;
      document.getElementById("price-amount").value = formatMoneyDigits(btn.getAttribute("data-price") || "");
      priceDialog.showModal();
    });
  });

  var priceForm = document.getElementById("form-price");
  if (priceForm) {
    priceForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/price", {
        place_slug: document.getElementById("price-place-input").value,
        room_number: document.getElementById("price-room-input").value,
        monthly_price: parseMoneyDigits(document.getElementById("price-amount").value)
      }, { dialog: priceDialog, form: priceForm, fallbackError: "Gagal mengubah harga kamar." });
    });
  }

  document.querySelectorAll("[data-toggle-invoice-status]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var nextStatus = btn.getAttribute("data-toggle-invoice-status");
      var room = btn.getAttribute("data-room");
      var place = getActivePlace(btn);
      var label = nextStatus === "PAID" ? "LUNAS" : "BELUM BAYAR";
      if (!window.confirm("Ubah status tagihan bulan ini untuk Kamar " + room + " menjadi " + label + "?")) return;
      btn.disabled = true;
      postJSON("/api/atur/invoice/status", {
        place_slug: place,
        room_number: room,
        status: nextStatus
      }, { fallbackError: "Gagal mengubah status tagihan." }).then(function (ok) {
        if (!ok) btn.disabled = false;
      });
    });
  });

  // Screen 4: Hierarchical Roles & Users management (/atur/users).
  var createUserDlg = document.getElementById("dialog-create-user");
  var editUserDlg = document.getElementById("dialog-edit-user");
  var deleteUserDlg = document.getElementById("dialog-delete-user");
  var createRoleDlg = document.getElementById("dialog-create-role");
  var editRoleDlg = document.getElementById("dialog-edit-role");
  var deleteRoleDlg = document.getElementById("dialog-delete-role");
  bindDialogClose(createUserDlg);
  bindDialogClose(editUserDlg);
  bindDialogClose(deleteUserDlg);
  bindDialogClose(createRoleDlg);
  bindDialogClose(editRoleDlg);
  bindDialogClose(deleteRoleDlg);

  function syncRolePermissions(selectEl, checkboxSelector) {
    if (!selectEl) return;
    var opt = selectEl.options[selectEl.selectedIndex];
    if (!opt) return;
    var perms = (opt.getAttribute("data-role-perms") || "").split(",").filter(Boolean);
    document.querySelectorAll(checkboxSelector).forEach(function (box) {
      box.checked = perms.indexOf(box.value) !== -1;
    });
  }

  var newUserRoleSelect = document.getElementById("new-user-role");
  if (newUserRoleSelect) {
    newUserRoleSelect.addEventListener("change", function () {
      syncRolePermissions(newUserRoleSelect, '#form-create-user input[name="perms"]');
    });
  }
  var editUserRoleSelect = document.getElementById("edit-user-role");
  if (editUserRoleSelect) {
    editUserRoleSelect.addEventListener("change", function () {
      syncRolePermissions(editUserRoleSelect, '#form-edit-user input[name="edit_perms"]');
    });
  }

  var openCreateBtn = document.getElementById("btn-open-create-user");
  if (openCreateBtn && createUserDlg) {
    openCreateBtn.addEventListener("click", function () {
      clearDialogError(createUserDlg);
      document.getElementById("form-create-user").reset();
      syncRolePermissions(newUserRoleSelect, '#form-create-user input[name="perms"]');
      createUserDlg.showModal();
    });
  }

  var createUserForm = document.getElementById("form-create-user");
  if (createUserForm) {
    createUserForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var perms = [];
      createUserForm.querySelectorAll('input[name="perms"]:checked').forEach(function (b) {
        perms.push(b.value);
      });
      postJSON("/api/atur/users", {
        username: document.getElementById("new-username").value.trim(),
        password: document.getElementById("new-password").value,
        role: document.getElementById("new-user-role").value,
        place_slug: document.getElementById("new-user-place").value,
        default_view: document.getElementById("new-user-view").value,
        permissions: perms
      }, { dialog: createUserDlg, form: createUserForm, notice: showUserNotice, fallbackError: "Gagal menambah pengguna." });
    });
  }

  document.querySelectorAll("[data-open-edit-user]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!editUserDlg) return;
      clearDialogError(editUserDlg);
      var id = btn.getAttribute("data-open-edit-user");
      var uname = btn.getAttribute("data-username");
      var role = btn.getAttribute("data-role");
      var place = btn.getAttribute("data-place") || "";
      var view = btn.getAttribute("data-view") || "kamar";
      var active = btn.getAttribute("data-active") === "true";
      var perms = (btn.getAttribute("data-perms") || "").split(",").filter(Boolean);

      document.getElementById("edit-user-title").textContent = "Atur Akses & Sandi · " + uname;
      document.getElementById("edit-user-id").value = id;
      document.getElementById("edit-user-role").value = role;
      document.getElementById("edit-user-place").value = place;
      document.getElementById("edit-user-view").value = view;
      document.getElementById("edit-user-active").checked = active;
      document.getElementById("edit-user-password").value = "";
      document.querySelectorAll('#form-edit-user input[name="edit_perms"]').forEach(function (b) {
        b.checked = perms.indexOf(b.value) !== -1;
      });
      editUserDlg.showModal();
    });
  });

  var editUserForm = document.getElementById("form-edit-user");
  if (editUserForm) {
    editUserForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var perms = [];
      editUserForm.querySelectorAll('input[name="edit_perms"]:checked').forEach(function (b) {
        perms.push(b.value);
      });
      postJSON("/api/atur/users/update", {
        id: parseInt(document.getElementById("edit-user-id").value, 10),
        role: document.getElementById("edit-user-role").value,
        place_slug: document.getElementById("edit-user-place").value,
        default_view: document.getElementById("edit-user-view").value,
        permissions: perms,
        is_active: document.getElementById("edit-user-active").checked,
        password: document.getElementById("edit-user-password").value
      }, { dialog: editUserDlg, form: editUserForm, notice: showUserNotice, fallbackError: "Gagal menyimpan data pengguna." });
    });
  }

  document.querySelectorAll("[data-open-delete-user]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!deleteUserDlg) return;
      clearDialogError(deleteUserDlg);
      var id = btn.getAttribute("data-open-delete-user");
      var uname = btn.getAttribute("data-username");
      document.getElementById("delete-user-id").value = id;
      document.getElementById("delete-user-text").textContent =
        "Yakin mau hapus pengguna \"" + uname + "\"? Akun ini tidak akan bisa login lagi.";
      deleteUserDlg.showModal();
    });
  });

  var deleteUserForm = document.getElementById("form-delete-user");
  if (deleteUserForm) {
    deleteUserForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/users/delete", {
        id: parseInt(document.getElementById("delete-user-id").value, 10)
      }, { dialog: deleteUserDlg, form: deleteUserForm, notice: showUserNotice, fallbackError: "Gagal menghapus pengguna." });
    });
  }

  // Role CRUD modals.
  var openCreateRoleBtn = document.getElementById("btn-open-create-role");
  if (openCreateRoleBtn && createRoleDlg) {
    openCreateRoleBtn.addEventListener("click", function () {
      clearDialogError(createRoleDlg);
      document.getElementById("form-create-role").reset();
      createRoleDlg.showModal();
    });
  }

  var createRoleForm = document.getElementById("form-create-role");
  if (createRoleForm) {
    createRoleForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var perms = [];
      createRoleForm.querySelectorAll('input[name="create_role_perms"]:checked').forEach(function (b) {
        perms.push(b.value);
      });
      postJSON("/api/atur/roles", {
        slug: document.getElementById("new-role-slug").value.trim().toLowerCase(),
        name: document.getElementById("new-role-label").value.trim(),
        tier: parseInt(document.getElementById("new-role-tier").value, 10),
        permissions: perms
      }, { dialog: createRoleDlg, form: createRoleForm, notice: showUserNotice, fallbackError: "Gagal menambah role." });
    });
  }

  document.querySelectorAll("[data-open-edit-role]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!editRoleDlg) return;
      clearDialogError(editRoleDlg);
      var slug = btn.getAttribute("data-open-edit-role");
      var name = btn.getAttribute("data-role-name") || "";
      var tier = btn.getAttribute("data-role-tier") || "25";
      var perms = (btn.getAttribute("data-role-perms") || "").split(",").filter(Boolean);

      document.getElementById("edit-role-title").textContent = "Edit Role · " + name;
      document.getElementById("edit-role-slug").value = slug;
      document.getElementById("edit-role-label").value = name;
      document.getElementById("edit-role-tier").value = tier;
      document.querySelectorAll('#form-edit-role input[name="edit_role_perms"]').forEach(function (b) {
        b.checked = perms.indexOf(b.value) !== -1;
      });
      editRoleDlg.showModal();
    });
  });

  var editRoleForm = document.getElementById("form-edit-role");
  if (editRoleForm) {
    editRoleForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var perms = [];
      editRoleForm.querySelectorAll('input[name="edit_role_perms"]:checked').forEach(function (b) {
        perms.push(b.value);
      });
      postJSON("/api/atur/roles/update", {
        slug: document.getElementById("edit-role-slug").value,
        name: document.getElementById("edit-role-label").value.trim(),
        tier: parseInt(document.getElementById("edit-role-tier").value, 10),
        permissions: perms
      }, { dialog: editRoleDlg, form: editRoleForm, notice: showUserNotice, fallbackError: "Gagal mengubah role." });
    });
  }

  document.querySelectorAll("[data-open-delete-role]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!deleteRoleDlg) return;
      clearDialogError(deleteRoleDlg);
      var slug = btn.getAttribute("data-open-delete-role");
      var name = btn.getAttribute("data-role-name") || slug;
      document.getElementById("delete-role-slug").value = slug;
      document.getElementById("delete-role-text").textContent =
        "Yakin mau hapus role \"" + name + "\"? Pengguna yang memakai role ini akan dipindahkan ke Normal User.";
      deleteRoleDlg.showModal();
    });
  });

  var deleteRoleForm = document.getElementById("form-delete-role");
  if (deleteRoleForm) {
    deleteRoleForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/roles/delete", {
        slug: document.getElementById("delete-role-slug").value
      }, { dialog: deleteRoleDlg, form: deleteRoleForm, notice: showUserNotice, fallbackError: "Gagal menghapus role." });
    });
  }

  // Bank Accounts CRUD (/atur/bank).
  var createBankDlg = document.getElementById("dialog-create-bank");
  var editBankDlg = document.getElementById("dialog-edit-bank");
  var deleteBankDlg = document.getElementById("dialog-delete-bank");
  bindDialogClose(createBankDlg);
  bindDialogClose(editBankDlg);
  bindDialogClose(deleteBankDlg);

  var openBankBtn = document.getElementById("btn-open-create-bank");
  if (openBankBtn && createBankDlg) {
    openBankBtn.addEventListener("click", function () {
      clearDialogError(createBankDlg);
      document.getElementById("form-create-bank").reset();
      createBankDlg.showModal();
    });
  }
  var createBankForm = document.getElementById("form-create-bank");
  if (createBankForm) {
    createBankForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/bank", {
        bank_name: document.getElementById("bank-name").value.trim(),
        account_number: document.getElementById("bank-number").value.trim(),
        account_holder: document.getElementById("bank-holder").value.trim(),
        make_active: document.getElementById("bank-make-active").checked
      }, { dialog: createBankDlg, form: createBankForm, notice: showBankNotice, fallbackError: "Gagal menyimpan rekening." });
    });
  }

  document.querySelectorAll("[data-open-edit-bank]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!editBankDlg) return;
      clearDialogError(editBankDlg);
      var id = btn.getAttribute("data-open-edit-bank");
      var name = btn.getAttribute("data-bank-name") || "";
      var holder = btn.getAttribute("data-bank-holder") || "";
      var masked = btn.getAttribute("data-bank-masked") || "";
      document.getElementById("edit-bank-id").value = id;
      document.getElementById("edit-bank-name").value = name;
      document.getElementById("edit-bank-holder").value = holder;
      document.getElementById("edit-bank-number").value = "";
      var helper = document.getElementById("edit-bank-masked-helper");
      if (helper) {
        helper.textContent = masked
          ? "Nomor saat ini: " + masked + ". Kosongkan jika tidak ingin mengganti nomor rekening."
          : "Kosongkan jika tidak ingin mengganti nomor rekening.";
      }
      editBankDlg.showModal();
    });
  });

  var editBankForm = document.getElementById("form-edit-bank");
  if (editBankForm) {
    editBankForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/bank/update", {
        id: parseInt(document.getElementById("edit-bank-id").value, 10),
        bank_name: document.getElementById("edit-bank-name").value.trim(),
        account_number: document.getElementById("edit-bank-number").value.trim(),
        account_holder: document.getElementById("edit-bank-holder").value.trim()
      }, { dialog: editBankDlg, form: editBankForm, notice: showBankNotice, fallbackError: "Gagal mengubah rekening." });
    });
  }

  document.querySelectorAll("[data-activate-bank]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      btn.disabled = true;
      postJSON("/api/atur/bank/activate", {
        id: parseInt(btn.getAttribute("data-activate-bank"), 10)
      }, { notice: showBankNotice, fallbackError: "Gagal mengaktifkan rekening." }).then(function (ok) {
        if (!ok) btn.disabled = false;
      });
    });
  });

  document.querySelectorAll("[data-delete-bank]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var id = btn.getAttribute("data-delete-bank");
      var label = btn.getAttribute("data-bank-label") || "rekening ini";
      if (deleteBankDlg) {
        clearDialogError(deleteBankDlg);
        document.getElementById("delete-bank-id").value = id;
        document.getElementById("delete-bank-text").textContent = "Yakin mau hapus rekening " + label + "?";
        deleteBankDlg.showModal();
      } else {
        if (!window.confirm("Yakin mau hapus " + label + "?")) return;
        postJSON("/api/atur/bank/delete", { id: parseInt(id, 10) }, { notice: showBankNotice, fallbackError: "Gagal menghapus rekening." });
      }
    });
  });

  var deleteBankForm = document.getElementById("form-delete-bank");
  if (deleteBankForm) {
    deleteBankForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/bank/delete", {
        id: parseInt(document.getElementById("delete-bank-id").value, 10)
      }, { dialog: deleteBankDlg, form: deleteBankForm, notice: showBankNotice, fallbackError: "Gagal menghapus rekening." });
    });
  }

  var revealBankDlg = document.getElementById("dialog-reveal-bank");
  bindDialogClose(revealBankDlg);
  var revealHideTimer = null;

  function clearRevealedBank() {
    if (revealHideTimer) {
      clearTimeout(revealHideTimer);
      revealHideTimer = null;
    }
    var resultBox = document.getElementById("reveal-bank-result");
    var numEl = document.getElementById("reveal-bank-number");
    var copyStatus = document.getElementById("reveal-bank-copy-status");
    if (resultBox) resultBox.classList.add("hidden");
    if (numEl) numEl.textContent = "";
    if (copyStatus) copyStatus.textContent = "";
  }

  function loadBankChallenge() {
    var promptEl = document.getElementById("reveal-bank-prompt");
    var tokenEl = document.getElementById("reveal-bank-token");
    var answerEl = document.getElementById("reveal-bank-answer");
    if (promptEl) promptEl.textContent = "Memuat verifikasi...";
    if (tokenEl) tokenEl.value = "";
    if (answerEl) answerEl.value = "";
    fetch("/api/atur/bank/challenge", { cache: "no-store" })
      .then(parseResponse)
      .then(function (res) {
        logAPI("GET", "/api/atur/bank/challenge", res.status, res.ok, res.body.error);
        if (!res.ok) throw new Error(res.body.error || friendlyHTTPError(res.status));
        if (promptEl) promptEl.textContent = res.body.prompt || "Selesaikan verifikasi:";
        if (tokenEl) tokenEl.value = res.body.token || "";
        if (answerEl) answerEl.focus();
      })
      .catch(function (err) {
        logAPI("GET", "/api/atur/bank/challenge", 0, false, err && err.message);
        if (promptEl) promptEl.textContent = "Verifikasi gagal dimuat";
        showDialogError(revealBankDlg, err.message || "Gagal memuat verifikasi.");
      });
  }

  if (revealBankDlg) {
    revealBankDlg.addEventListener("close", clearRevealedBank);
  }

  document.querySelectorAll("[data-open-reveal-bank]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!revealBankDlg) return;
      clearDialogError(revealBankDlg);
      clearRevealedBank();
      var id = btn.getAttribute("data-open-reveal-bank");
      var name = btn.getAttribute("data-bank-name") || "";
      var holder = btn.getAttribute("data-bank-holder") || "";
      var masked = btn.getAttribute("data-bank-masked") || "";
      document.getElementById("reveal-bank-id").value = id;
      var meta = document.getElementById("reveal-bank-meta");
      if (meta) {
        meta.textContent = name + " (" + masked + ") · a.n. " + holder;
      }
      revealBankDlg.showModal();
      loadBankChallenge();
    });
  });

  var refreshChallengeBtn = document.getElementById("btn-refresh-bank-challenge");
  if (refreshChallengeBtn) {
    refreshChallengeBtn.addEventListener("click", function () {
      clearDialogError(revealBankDlg);
      clearRevealedBank();
      loadBankChallenge();
    });
  }

  var revealBankForm = document.getElementById("form-reveal-bank");
  if (revealBankForm) {
    revealBankForm.addEventListener("submit", function (e) {
      e.preventDefault();
      clearDialogError(revealBankDlg);
      var submitBtn = revealBankForm.querySelector('button[type="submit"]');
      if (submitBtn) submitBtn.disabled = true;
      fetch("/api/atur/bank/reveal", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          id: parseInt(document.getElementById("reveal-bank-id").value, 10),
          token: document.getElementById("reveal-bank-token").value,
          answer: document.getElementById("reveal-bank-answer").value.trim()
        })
      })
        .then(parseResponse)
        .then(function (res) {
          logAPI("POST", "/api/atur/bank/reveal", res.status, res.ok, res.body.error);
          if (!res.ok) throw new Error(res.body.error || friendlyHTTPError(res.status));
          document.getElementById("reveal-bank-number").textContent = res.body.account_number || "";
          document.getElementById("reveal-bank-result").classList.remove("hidden");
          document.getElementById("reveal-bank-copy-status").textContent = "Nomor disembunyikan otomatis dalam 30 detik.";
          if (revealHideTimer) clearTimeout(revealHideTimer);
          revealHideTimer = setTimeout(clearRevealedBank, 30000);
        })
        .catch(function (err) {
          clearRevealedBank();
          showDialogError(revealBankDlg, err.message || "Verifikasi gagal.");
          loadBankChallenge();
        })
        .finally(function () {
          if (submitBtn) submitBtn.disabled = false;
        });
    });
  }

  var copyBankBtn = document.getElementById("btn-copy-bank-number");
  if (copyBankBtn) {
    copyBankBtn.addEventListener("click", function () {
      var num = (document.getElementById("reveal-bank-number") || {}).textContent || "";
      if (!num || !navigator.clipboard) return;
      navigator.clipboard.writeText(num).then(function () {
        var st = document.getElementById("reveal-bank-copy-status");
        if (st) st.textContent = "Nomor rekening disalin ke clipboard.";
      });
    });
  }

  // Places CRUD (/atur).
  var createPlaceDlg = document.getElementById("dialog-create-place");
  var editPlaceDlg = document.getElementById("dialog-edit-place");
  var deletePlaceDlg = document.getElementById("dialog-delete-place");
  bindDialogClose(createPlaceDlg);
  bindDialogClose(editPlaceDlg);
  bindDialogClose(deletePlaceDlg);

  var openPlaceBtn = document.getElementById("btn-open-create-place");
  if (openPlaceBtn && createPlaceDlg) {
    openPlaceBtn.addEventListener("click", function () {
      clearDialogError(createPlaceDlg);
      document.getElementById("form-create-place").reset();
      createPlaceDlg.showModal();
    });
  }
  var createPlaceForm = document.getElementById("form-create-place");
  if (createPlaceForm) {
    createPlaceForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/places", {
        name: document.getElementById("place-name-input").value.trim(),
        slug: document.getElementById("place-slug-input").value.trim().toLowerCase()
      }, { dialog: createPlaceDlg, form: createPlaceForm, notice: showPlaceNotice, fallbackError: "Gagal menambah lokasi." });
    });
  }

  document.querySelectorAll("[data-open-edit-place]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!editPlaceDlg) return;
      clearDialogError(editPlaceDlg);
      var slug = btn.getAttribute("data-open-edit-place");
      var name = btn.getAttribute("data-place-name") || "";
      document.getElementById("edit-place-old-slug").value = slug;
      document.getElementById("edit-place-new-slug").value = slug;
      document.getElementById("edit-place-name").value = name;
      editPlaceDlg.showModal();
    });
  });

  var editPlaceForm = document.getElementById("form-edit-place");
  if (editPlaceForm) {
    editPlaceForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/places/update", {
        old_slug: document.getElementById("edit-place-old-slug").value,
        new_slug: document.getElementById("edit-place-new-slug").value.trim().toLowerCase(),
        name: document.getElementById("edit-place-name").value.trim()
      }, { dialog: editPlaceDlg, form: editPlaceForm, notice: showPlaceNotice, fallbackError: "Gagal mengubah lokasi." });
    });
  }

  document.querySelectorAll("[data-open-delete-place]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!deletePlaceDlg) return;
      clearDialogError(deletePlaceDlg);
      var slug = btn.getAttribute("data-open-delete-place");
      var name = btn.getAttribute("data-place-name") || slug;
      document.getElementById("delete-place-slug").value = slug;
      document.getElementById("delete-place-text").textContent =
        "Yakin mau hapus lokasi \"" + name + "\" (/" + slug + ")? Semua kamar, tagihan, dan bukti pembayaran di lokasi ini akan dihapus permanen.";
      deletePlaceDlg.showModal();
    });
  });

  var deletePlaceForm = document.getElementById("form-delete-place");
  if (deletePlaceForm) {
    deletePlaceForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/places/delete", {
        slug: document.getElementById("delete-place-slug").value
      }, { dialog: deletePlaceDlg, form: deletePlaceForm, notice: showPlaceNotice, fallbackError: "Gagal menghapus lokasi." });
    });
  }

  // Admin WhatsApp notification recipients (/atur/notifikasi).
  var showNotifyNotice = makeNotice(document.getElementById("notify-notice"));
  var createNotifyDlg = document.getElementById("dialog-create-notify");
  bindDialogClose(createNotifyDlg);

  var openNotifyBtn = document.getElementById("btn-open-create-notify");
  if (openNotifyBtn && createNotifyDlg) {
    openNotifyBtn.addEventListener("click", function () {
      clearDialogError(createNotifyDlg);
      var f = document.getElementById("form-create-notify");
      if (f) f.reset();
      createNotifyDlg.showModal();
    });
  }

  var createNotifyForm = document.getElementById("form-create-notify");
  if (createNotifyForm) {
    createNotifyForm.addEventListener("submit", function (e) {
      e.preventDefault();
      postJSON("/api/atur/notifikasi", {
        label: document.getElementById("notify-label").value.trim(),
        phone: document.getElementById("notify-phone").value.trim()
      }, { dialog: createNotifyDlg, form: createNotifyForm, notice: showNotifyNotice, fallbackError: "Gagal menambah nomor notifikasi." });
    });
  }

  document.querySelectorAll("[data-toggle-notify]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      btn.disabled = true;
      postJSON("/api/atur/notifikasi/toggle", {
        id: parseInt(btn.getAttribute("data-toggle-notify"), 10),
        is_active: btn.getAttribute("data-next-active") === "true"
      }, { notice: showNotifyNotice, fallbackError: "Gagal mengubah status penerima." }).then(function (ok) {
        if (!ok) btn.disabled = false;
      });
    });
  });

  document.querySelectorAll("[data-delete-notify]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var id = parseInt(btn.getAttribute("data-delete-notify"), 10);
      var label = btn.getAttribute("data-notify-label") || "nomor ini";
      if (!window.confirm("Yakin mau hapus penerima notifikasi " + label + "?")) return;
      btn.disabled = true;
      postJSON("/api/atur/notifikasi/delete", { id: id }, {
        notice: showNotifyNotice,
        fallbackError: "Gagal menghapus nomor notifikasi."
      }).then(function (ok) {
        if (!ok) btn.disabled = false;
      });
    });
  });

  // Single-button searchable location dropdown (/atur/print-qr, /atur/verifikasi)
  document.querySelectorAll("[data-place-dropdown]").forEach(function (dd) {
    var trigger = dd.querySelector("[data-place-dd-trigger]");
    var menu = dd.querySelector("[data-place-dd-menu]");
    var search = dd.querySelector("[data-place-dd-search]");
    var items = Array.prototype.slice.call(dd.querySelectorAll("[data-place-dd-item]"));
    var emptyEl = dd.querySelector("[data-place-dd-empty]");
    if (!trigger || !menu) return;

    function closeMenu() {
      menu.classList.add("hidden");
      trigger.setAttribute("aria-expanded", "false");
    }
    function openMenu() {
      menu.classList.remove("hidden");
      trigger.setAttribute("aria-expanded", "true");
      if (search) {
        search.value = "";
        filterItems("");
        search.focus();
      }
    }
    function filterItems(q) {
      var needle = q.trim().toLowerCase();
      var shown = 0;
      items.forEach(function (el) {
        var hay = (el.getAttribute("data-place-dd-item") || el.textContent || "").toLowerCase();
        var match = !needle || hay.indexOf(needle) !== -1;
        el.classList.toggle("hidden", !match);
        if (match) shown++;
      });
      if (emptyEl) emptyEl.classList.toggle("hidden", shown > 0);
    }

    trigger.addEventListener("click", function (e) {
      e.stopPropagation();
      if (menu.classList.contains("hidden")) openMenu();
      else closeMenu();
    });
    if (search) {
      search.addEventListener("input", function () { filterItems(search.value); });
      search.addEventListener("keydown", function (e) {
        if (e.key === "Escape") { closeMenu(); trigger.focus(); }
      });
    }
    document.addEventListener("click", function (e) {
      if (!dd.contains(e.target)) closeMenu();
    });
    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && !menu.classList.contains("hidden")) {
        closeMenu();
        trigger.focus();
      }
    });
  });

  // Cashflow recap CRUD (/atur/keuangan)
  var cashflowDlg = document.getElementById("dialog-cashflow");
  bindDialogClose(cashflowDlg);
  var cashflowForm = document.getElementById("form-cashflow");
  var cashflowNotice = document.getElementById("cashflow-notice");
  function showCashflowNotice(msg, isError) {
    if (!cashflowNotice) return;
    cashflowNotice.textContent = msg;
    cashflowNotice.className = "alert " + (isError ? "alert--error" : "alert--success");
  }
  var openCreateCashflowBtn = document.getElementById("btn-open-create-cashflow");
  if (openCreateCashflowBtn && cashflowDlg) {
    openCreateCashflowBtn.addEventListener("click", function () {
      clearDialogError(cashflowDlg);
      document.getElementById("cashflow-dialog-title").textContent = "Catat Transaksi Kas";
      document.getElementById("cf-id").value = "";
      document.getElementById("cf-kind").value = "IN";
      document.getElementById("cf-category").value = "";
      document.getElementById("cf-amount").value = "";
      document.getElementById("cf-desc").value = "";
      cashflowDlg.showModal();
    });
  }
  document.querySelectorAll("[data-edit-cashflow]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!cashflowDlg) return;
      clearDialogError(cashflowDlg);
      document.getElementById("cashflow-dialog-title").textContent = "Edit Transaksi Kas";
      document.getElementById("cf-id").value = btn.getAttribute("data-edit-cashflow") || "";
      document.getElementById("cf-date").value = btn.getAttribute("data-date") || "";
      document.getElementById("cf-place").value = btn.getAttribute("data-place") || "";
      document.getElementById("cf-kind").value = btn.getAttribute("data-kind") || "IN";
      document.getElementById("cf-category").value = btn.getAttribute("data-category") || "";
      var rawAmt = btn.getAttribute("data-amount") || "";
      document.getElementById("cf-amount").value = rawAmt ? rawAmt.replace(/\B(?=(\d{3})+(?!\d))/g, ".") : "";
      document.getElementById("cf-desc").value = btn.getAttribute("data-desc") || "";
      cashflowDlg.showModal();
    });
  });
  if (cashflowForm) {
    cashflowForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var idVal = parseInt(document.getElementById("cf-id").value || "0", 10);
      var amtDigits = (document.getElementById("cf-amount").value || "").replace(/\D/g, "");
      var payload = {
        entry_date: document.getElementById("cf-date").value,
        place_slug: document.getElementById("cf-place").value,
        kind: document.getElementById("cf-kind").value,
        category: document.getElementById("cf-category").value.trim(),
        amount_idr: parseInt(amtDigits || "0", 10),
        description: document.getElementById("cf-desc").value.trim()
      };
      var endpoint = "/api/atur/keuangan";
      if (idVal > 0) {
        payload.id = idVal;
        endpoint = "/api/atur/keuangan/update";
      }
      postJSON(endpoint, payload, {
        dialog: cashflowDlg,
        form: cashflowForm,
        notice: showCashflowNotice,
        fallbackError: "Gagal menyimpan transaksi kas."
      });
    });
  }
  document.querySelectorAll("[data-delete-cashflow]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var id = parseInt(btn.getAttribute("data-delete-cashflow"), 10);
      var label = btn.getAttribute("data-label") || "transaksi ini";
      if (!window.confirm("Yakin mau hapus catatan " + label + "?")) return;
      btn.disabled = true;
      postJSON("/api/atur/keuangan/delete", { id: id }, {
        notice: showCashflowNotice,
        fallbackError: "Gagal menghapus transaksi kas."
      }).then(function (ok) {
        if (!ok) btn.disabled = false;
      });
    });
  });
})();
