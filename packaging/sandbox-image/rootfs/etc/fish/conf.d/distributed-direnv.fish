# Checkout environments apply only to interactive terminals.
if status is-interactive
    direnv hook fish | source
end
